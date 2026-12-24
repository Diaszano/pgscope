package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxLine is the longest message accepted, as in the HTTP transport.
	maxLine = mcp.DefaultMaxRequestBodyBytes
	// answerLimit is how long the calls already read may take once the input ends. It is longer than
	// the 10 s a database discovery may take, so a call that waits for one still gets its answer.
	answerLimit = 15 * time.Second
	// writeGrace is the time left, after answerLimit, to write the answers of the calls it cancelled.
	writeGrace = time.Second

	methodListen = "subscriptions/listen"
)

// Stdio returns a transport with one JSON-RPC message per line, for a single session. Unlike the
// one of the SDK, it skips the lines it cannot accept and answers the calls already read before
// it ends with the input.
func Stdio(in io.Reader, out io.Writer, logger *slog.Logger) mcp.Transport {
	return &stdioTransport{in: in, out: out, logger: logger}
}

type stdioTransport struct {
	in     io.Reader
	out    io.Writer
	logger *slog.Logger
}

// Connect keeps ctx because the SDK hides the end of the session's context from Read.
func (t *stdioTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c := &stdioConn{
		out:      t.out,
		messages: make(chan jsonrpc.Message),
		writing:  make(chan struct{}, 1),
		gaveUp:   make(chan struct{}),
		progress: make(chan struct{}, 1),
		pending:  map[jsonrpc.ID]bool{},
		dropped:  map[jsonrpc.ID]bool{},
	}
	ctx, c.end = context.WithCancel(ctx)
	c.ended = ctx.Done()
	go c.readLines(t.in, t.logger)
	return c, nil
}

type stdioConn struct {
	out      io.Writer
	messages chan jsonrpc.Message // closed at the end of the input
	ended    <-chan struct{}      // closed by Close or with the session's context
	end      context.CancelFunc
	writing  chan struct{} // holds one value during a write
	gaveUp   chan struct{} // closed when writes must stop waiting for the client
	progress chan struct{} // holds one value when an answer was written since the last look

	mu        sync.Mutex
	pending   map[jsonrpc.ID]bool // calls read and not answered yet
	dropped   map[jsonrpc.ID]bool // calls the client cancelled, which get no answer
	answering int                 // answers being written
}

func (*stdioConn) SessionID() string { return "" }

func (c *stdioConn) Close() error {
	c.end()
	return nil
}

// readLines runs apart from Read because a read of stdin cannot be interrupted.
func (c *stdioConn) readLines(in io.Reader, logger *slog.Logger) {
	defer close(c.messages)
	input := newLineReader(in)
	for {
		line, tooLong, err := readLine(input)
		if tooLong {
			logger.Warn("stdin line ignored: it is too long")
		} else if len(bytes.TrimSpace(line)) > 0 {
			msg, decodeErr := jsonrpc.DecodeMessage(line)
			if decodeErr != nil { // its text can quote the line
				logger.Warn("stdin line ignored: it is not a JSON-RPC message")
			} else {
				select {
				case c.messages <- msg:
				case <-c.ended:
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func newLineReader(in io.Reader) *bufio.Reader { return bufio.NewReaderSize(in, 64<<10) }

// readLine returns the next line with its end. It drops the content of a line over maxLine.
func readLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if tooLong = tooLong || len(line)+len(bytes.TrimSuffix(part, []byte("\n"))) > maxLine; tooLong {
			line = nil
		} else {
			line = append(line, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, tooLong, err
		}
	}
}

// Read returns io.EOF, which makes the SDK cancel the pending calls, only once they are answered,
// answerLimit passed or the session ended.
func (c *stdioConn) Read(context.Context) (jsonrpc.Message, error) {
	select {
	case msg, ok := <-c.messages:
		if ok {
			c.track(msg)
			return msg, nil
		}
	case <-c.ended:
		return nil, io.EOF
	}
	time.AfterFunc(answerLimit+writeGrace, func() { close(c.gaveUp) })
	limit := time.After(answerLimit)
	for !c.allAnswered() {
		select {
		case <-c.progress:
		case <-limit:
			return nil, io.EOF
		case <-c.ended:
			return nil, io.EOF
		}
	}
	return nil, io.EOF
}

// track remembers a call by its id and not in a counter: the SDK never answers a call that repeats
// the id of a pending one. A subscription is not tracked: it lasts until the session ends.
func (c *stdioConn) track(msg jsonrpc.Message) {
	if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() && req.Method != methodListen {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.pending[req.ID] = true
	}
}

func (c *stdioConn) allAnswered() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending) == 0 && c.answering == 0
}

// DropResponse is the optional interface the SDK calls when the client cancels a call: the
// protocol says it gets no answer. The SDK still passes the answer to Write.
func (c *stdioConn) DropResponse(id jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropped[id] = true
}

// startAnswer forgets the call before its answer is written: from then on the client may reuse the id.
func (c *stdioConn) startAnswer(id jsonrpc.ID) (dropped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dropped = c.dropped[id]
	delete(c.dropped, id)
	delete(c.pending, id)
	c.answering++
	return dropped
}

func (c *stdioConn) endAnswer() {
	c.mu.Lock()
	c.answering--
	c.mu.Unlock()
	select {
	case c.progress <- struct{}{}:
	default:
	}
}

// Write sends one message. Any error makes the SDK end the session.
func (c *stdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if answer, ok := msg.(*jsonrpc.Response); ok {
		dropped := c.startAnswer(answer.ID)
		defer c.endAnswer()
		if dropped {
			return nil
		}
	}
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return err
	}
	errGaveUp := errors.New("the client does not read stdout")
	select {
	case c.writing <- struct{}{}:
	case <-c.gaveUp:
		return errGaveUp
	}
	written := make(chan error, 1)
	go func() { // a write to a full pipe cannot be interrupted
		_, err := c.out.Write(append(data, '\n'))
		<-c.writing
		written <- err
	}()
	select {
	case err := <-written:
		return err
	case <-c.gaveUp:
		return errGaveUp
	}
}
