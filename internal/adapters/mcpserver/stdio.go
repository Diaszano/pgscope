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
	// maxLine is the limit of the SDK for stdio. It is larger than the one of HTTP because the sender
	// of a skipped line gets no answer and waits.
	maxLine = mcp.DefaultMaxLineLength
	// answerLimit is how long the calls already read may take once the input ends. It is longer than
	// the 10 s a database discovery may take, so a call that waits for one still gets its answer.
	answerLimit = 15 * time.Second
	// writeGrace is the time left, after answerLimit, to write the answers of the calls it cancelled.
	writeGrace = time.Second

	methodListen = "subscriptions/listen"
)

// StdioTransport carries one JSON-RPC message per line, for a single session. Unlike the one of the
// SDK, it skips the lines it cannot accept and answers the calls already read before it ends with
// the input.
type StdioTransport struct {
	in     io.Reader
	out    io.Writer
	logger *slog.Logger
	stuck  chan struct{}
}

// NewStdio returns a transport that reads in and writes to out.
func NewStdio(in io.Reader, out io.Writer, logger *slog.Logger) *StdioTransport {
	return &StdioTransport{in: in, out: out, logger: logger, stuck: make(chan struct{})}
}

// Stuck is closed when the input ended and the session had all the time it may take to end. If it
// is still running, it waits for a write that cannot be interrupted.
func (t *StdioTransport) Stuck() <-chan struct{} { return t.stuck }

// Connect keeps ctx because the SDK hides the end of the session's context from Read.
func (t *StdioTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c := &stdioConn{
		out:      t.out,
		messages: make(chan jsonrpc.Message),
		writing:  make(chan struct{}, 1),
		giveUp:   sync.OnceFunc(func() { close(t.stuck) }),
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
	giveUp   func()
	progress chan struct{} // holds one value when an answer started since the last look
	writing  chan struct{} // holds one value during a write; synctest cannot wait on a mutex

	mu      sync.Mutex
	pending map[jsonrpc.ID]bool // calls read and not answered yet
	dropped map[jsonrpc.ID]bool // calls the client cancelled, which get no answer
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
	time.AfterFunc(answerLimit+writeGrace, c.giveUp)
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
	return len(c.pending) == 0
}

// DropResponse is the optional interface the SDK calls when the client cancels a call: the
// protocol says it gets no answer. The SDK still passes the answer to Write.
func (c *stdioConn) DropResponse(id jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropped[id] = true
}

// startAnswer forgets the call before its answer is written: from then on the client may reuse the
// id, and the SDK does not end the session during a write.
func (c *stdioConn) startAnswer(id jsonrpc.ID) (dropped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dropped = c.dropped[id]
	delete(c.dropped, id)
	delete(c.pending, id)
	select {
	case c.progress <- struct{}{}:
	default:
	}
	return dropped
}

// Write sends one message. Any error makes the SDK end the session.
func (c *stdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if answer, ok := msg.(*jsonrpc.Response); ok && c.startAnswer(answer.ID) {
		return nil
	}
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return err
	}
	c.writing <- struct{}{}
	defer func() { <-c.writing }()
	_, err = c.out.Write(append(data, '\n'))
	return err
}
