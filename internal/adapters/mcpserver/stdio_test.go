package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
)

const stdioMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

func stdioRequest(id int, method, params string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{%s%s}}`+"\n", id, method, params, stdioMeta)
}

func stdioCall(id int) string {
	return stdioRequest(id, "tools/call", `"name":"list_databases","arguments":{},`)
}

func slowLister(d time.Duration) *stubLister {
	return &stubLister{list: func(ctx context.Context) ([]app.DatabaseInfo, error) {
		select {
		case <-time.After(d):
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
}

type stdioResult struct {
	err  error
	took time.Duration
	logs string
}

// serveInput serves input, which then ends, and waits for the session. It must run in a synctest bubble.
func serveInput(ctx context.Context, lister DatabaseLister, input io.Reader, out io.Writer) stdioResult {
	logger, logs := newLogger()
	start := time.Now()
	transport := NewStdio(input, out, logger)
	done := make(chan error, 1)
	go func() {
		done <- New("1.2.3", lister, nil, nil, nil, nil, nil, true, false, Confirmation{}, logger).Run(ctx, transport)
	}()
	var err error
	select {
	case err = <-done:
	case <-transport.Stuck():
		err = errors.New("stuck")
	}
	return stdioResult{err: err, took: time.Since(start), logs: logs.String()}
}

// answeredIDs returns the sorted ids in out, which must hold one JSON-RPC message per line.
func answeredIDs(t *testing.T, out string) []string {
	t.Helper()
	ids := []string{}
	for line := range strings.Lines(out) {
		var m struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.JSONRPC != "2.0" || !strings.HasSuffix(line, "\n") {
			t.Fatalf("not one message per line: %q (%v)", line, err)
		}
		ids = append(ids, string(m.ID))
	}
	slices.Sort(ids)
	return ids
}

func assertIDs(t *testing.T, out string, want ...string) {
	t.Helper()
	if got := answeredIDs(t, out); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("answered ids = %v, want %v; output:\n%s", got, want, out)
	}
}

func TestStdioAnswersEveryRequestBeforeEnding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var input strings.Builder
		var want []string
		for i := range 30 {
			input.WriteString(stdioCall(i))
			want = append(want, fmt.Sprint(i))
		}
		// Not synchronised: the race detector reports writes that overlap.
		var out bytes.Buffer
		r := serveInput(t.Context(), slowLister(10*time.Second), strings.NewReader(input.String()), &out)
		if r.err != nil || r.took != 10*time.Second {
			t.Errorf("err = %v after %v", r.err, r.took)
		}
		assertIDs(t, out.String(), want...)
	})
}

func TestStdioSkipsRefusedLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := []string{
			"s3cret garbage", "[]", `{"foo":1}`, `{"jsonrpc":"2.0"}`, "null", `{"jsonrpc":"2.0","id":{},"method":"s3cret"}`,
			"[" + strings.TrimSpace(stdioCall(9)) + "]", strings.Repeat("s3cret", maxLine/6+1),
		}
		input := stdioCall(1) + "\n  \n\r\n" + strings.Join(refused, "\n") + "\n" +
			strings.TrimSpace(stdioCall(2)) + "\r\n" +
			strings.TrimSpace(stdioCall(3)) // the last line may have no end
		var out bytes.Buffer
		r := serveInput(t.Context(), &stubLister{}, strings.NewReader(input), &out)
		if r.err != nil || r.took != 0 {
			t.Errorf("err = %v after %v", r.err, r.took)
		}
		assertIDs(t, out.String(), "1", "2", "3")
		if n := strings.Count(r.logs, `"level":"WARN"`); n != len(refused) {
			t.Errorf("%d warnings, want %d:\n%s", n, len(refused), r.logs)
		}
		if strings.Contains(r.logs, "s3cret") {
			t.Errorf("the log quotes a line:\n%.500s", r.logs)
		}
	})
}

func TestStdioLineLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pad := func(id, size int) string {
			line := strings.TrimSpace(stdioCall(id))
			return line + strings.Repeat(" ", size-len(line)) + "\n"
		}
		var out bytes.Buffer
		r := serveInput(t.Context(), &stubLister{}, strings.NewReader(pad(1, maxLine)+pad(2, maxLine+1)+stdioCall(3)), &out)
		if r.err != nil {
			t.Error(r.err)
		}
		assertIDs(t, out.String(), "1", "3")
	})
}

// zeros is an endless line.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestReadLineDoesNotHoldALongLine(t *testing.T) {
	input := newLineReader(io.MultiReader(io.LimitReader(zeros{}, 32*maxLine), strings.NewReader("\nnext\n")))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	line, tooLong, err := readLine(input)
	runtime.ReadMemStats(&after)
	if len(line) != 0 || !tooLong || err != nil {
		t.Errorf("%d bytes, tooLong = %v, err = %v", len(line), tooLong, err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 16*maxLine {
		t.Errorf("a line of %d bytes allocated %d", 32*maxLine, used)
	}
	if line, tooLong, err := readLine(input); string(line) != "next\n" || tooLong || err != nil {
		t.Errorf("next line = %q, %v, %v", line, tooLong, err)
	}
}

func TestStdioStopsWaitingForAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		r := serveInput(t.Context(), slowLister(time.Hour), strings.NewReader(stdioCall(1)), &out)
		if r.err != nil || r.took != answerLimit {
			t.Errorf("err = %v after %v, want %v", r.err, r.took, answerLimit)
		}
	})
}

func TestStdioEndsWithItsContext(t *testing.T) {
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprintf("stdin open %v", open), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, client := io.Pipe()
				defer func() { _ = client.Close() }()
				go func() {
					_, _ = io.WriteString(client, stdioCall(1))
					if !open {
						_ = client.Close()
					}
				}()
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				var out bytes.Buffer
				if r := serveInput(ctx, slowLister(time.Hour), in, &out); r.took != time.Second {
					t.Errorf("ended after %v", r.took)
				}
			})
		})
	}
}

func TestStdioDoesNotWaitForWhatHasNoAnswer(t *testing.T) {
	const cancel1 = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1,` + stdioMeta + `}}` + "\n"
	for _, c := range []struct {
		name, input string
		want        []string
		took        time.Duration
	}{
		{"cancelled call", stdioCall(1) + cancel1, nil, 0},
		{"cancelled call among others", stdioCall(1) + cancel1 + stdioCall(2), []string{"2"}, 3 * time.Second},
		{"cancellation of an unknown call", cancel1 + stdioCall(2), []string{"2"}, 3 * time.Second},
		{"duplicate id", stdioCall(1) + stdioCall(1), []string{"1"}, 3 * time.Second},
		{"response nobody asked for", `{"jsonrpc":"2.0","id":5,"result":{}}` + "\n" + stdioCall(2), []string{"2"}, 3 * time.Second},
		{"nothing", "", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				r := serveInput(t.Context(), slowLister(3*time.Second), strings.NewReader(c.input), &out)
				if r.err != nil || r.took != c.took {
					t.Errorf("err = %v after %v, want %v", r.err, r.took, c.took)
				}
				assertIDs(t, out.String(), c.want...)
			})
		})
	}
}

// A subscription is only answered when it ends, so it must not delay the end of the session.
func TestStdioDoesNotWaitForASubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		listen := stdioRequest(1, "subscriptions/listen", `"notifications":{"toolsListChanged":true},`)
		r := serveInput(t.Context(), slowLister(3*time.Second), strings.NewReader(listen+stdioCall(2)), &out)
		if r.err != nil || r.took != 3*time.Second || !strings.Contains(out.String(), `"id":2`) {
			t.Errorf("err = %v after %v; output:\n%s", r.err, r.took, out.String())
		}
	})
}

// The SDK reads once after the end; nothing says it always will.
func TestStdioReadsAfterTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogger()
		transport := NewStdio(strings.NewReader(""), io.Discard, logger)
		conn, err := transport.Connect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := conn.Read(t.Context()); !errors.Is(err, io.EOF) {
				t.Errorf("err = %v", err)
			}
		}
		<-transport.Stuck()
		time.Sleep(time.Second) // a second timer would panic here
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestStdioEndsWhenAWriteFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, client := io.Pipe() // stays open
		defer func() { _ = client.Close() }()
		go func() { _, _ = io.WriteString(client, stdioCall(1)) }()
		broken := errors.New("broken pipe")
		r := serveInput(t.Context(), &stubLister{}, in, writerFunc(func([]byte) (int, error) { return 0, broken }))
		if !errors.Is(r.err, broken) || r.took != 0 {
			t.Errorf("err = %v after %v", r.err, r.took)
		}
	})
}

// The client closed stdin but keeps stdout open without reading it.
func TestStdioGivesUpOnABlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		r := serveInput(t.Context(), &stubLister{}, strings.NewReader(stdioCall(1)+stdioCall(2)), writerFunc(func(p []byte) (int, error) {
			<-release
			return len(p), nil
		}))
		if r.err == nil || r.took != answerLimit+writeGrace {
			t.Errorf("err = %v after %v", r.err, r.took)
		}
	})
}

func TestStdioServesPrompts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		input := stdioRequest(1, "prompts/list", "") +
			stdioRequest(2, "prompts/get", `"name":"tune_query","arguments":{"sql":"SELECT 1","database":"app"},`) +
			stdioRequest(3, "prompts/get", `"name":"tune_query","arguments":{},`)
		var out bytes.Buffer
		if r := serveInput(t.Context(), &stubLister{}, strings.NewReader(input), &out); r.err != nil {
			t.Fatal(r.err)
		}
		answers := map[string]string{}
		for line := range strings.Lines(out.String()) {
			var m struct {
				ID     json.RawMessage
				Result json.RawMessage
				Error  *struct{ Code int }
			}
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatal(err)
			}
			answers[string(m.ID)] = string(m.Result)
			if m.Error != nil {
				answers[string(m.ID)] = fmt.Sprint(m.Error.Code)
			}
		}
		if !strings.Contains(answers["1"], `"name":"diagnose_slow_database"`) || !strings.Contains(answers["1"], `"name":"tune_query"`) ||
			!strings.Contains(answers["2"], `Tune this PostgreSQL query:\n\nSELECT 1`) || !strings.Contains(answers["2"], `Pass database=\"app\" to every tool call.`) ||
			answers["3"] != "-32602" {
			t.Errorf("answers %q", answers)
		}
	})
}
