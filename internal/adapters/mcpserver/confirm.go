package mcpserver

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	codeDeclined    = "CONFIRMATION_DECLINED"
	codeUnavailable = "CONFIRMATION_UNAVAILABLE"
	confirmTTL      = 10 * time.Minute
	confirmInput    = "confirm"
	maxSQLShown     = 2000
	expiryBytes     = 8
	headBytes       = expiryBytes + 16 // the expiry and a random nonce, so no two questions share a state
)

// Confirmation says when to ask the user before a statement runs.
type Confirmation struct {
	Destructive func(sql string) []string // the reasons to ask; none means the statement runs
	Required    bool                      // refuse the statement when the client cannot ask
}

var confirmSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{confirmInput: map[string]any{"type": "boolean", "description": "Run this statement"}},
	"required":   []string{confirmInput},
}

// confirmer asks the user before a destructive statement runs. The protocol keeps no session, so the client
// sends the call again with the answer and the state of the question, which the server signs: the state
// holds the call it was issued for, and each one is spent once.
type confirmer struct {
	Confirmation
	key   []byte
	now   func() time.Time
	mu    sync.Mutex
	spent map[string]time.Time // states already answered, until they expire
	sweep time.Time            // when the expired states of spent are next removed
}

func newConfirmer(c Confirmation, now func() time.Time) *confirmer {
	key := make([]byte, sha256.Size)
	_, _ = rand.Read(key) // never fails
	return &confirmer{Confirmation: c, key: key, now: now, spent: map[string]time.Time{}}
}

// question is the error of a handler that must ask the user before it goes on.
type question struct{ result *mcp.CallToolResult }

func (*question) Error() string { return "the user must confirm" }

func declined() error {
	return fault.New(codeDeclined, "The statement was not confirmed and was not run.", false)
}

// check returns nil when sql may run in database ("" is the default one). Otherwise it returns a question
// for the user, or the public error of a call that must not run.
func (c *confirmer) check(ctx context.Context, sql, database, note string) error {
	reasons := c.Destructive(sql)
	if len(reasons) == 0 {
		return nil
	}
	req := ctx.Value(requestKey{}).(*mcp.CallToolRequest)
	if req.Params.RequestState == "" { // an answer without the state of its question is no answer
		if !canAsk(req.ClientCapabilities()) {
			if c.Required {
				return fault.New(codeUnavailable, "This statement needs user confirmation, which this client does not support. It was not run.", false)
			}
			return nil
		}
		return &question{&mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{confirmInput: &mcp.ElicitParams{
				Mode: "form", Message: questionText(reasons, sql, database, note), RequestedSchema: confirmSchema,
			}},
			RequestState: c.seal(ctx, req.Params),
		}}
	}
	answer, _ := req.Params.InputResponses[confirmInput].(*mcp.ElicitResult)
	if !c.spend(ctx, req.Params) || answer == nil || answer.Action != "accept" || answer.Content[confirmInput] != true {
		return declined()
	}
	return nil
}

// canAsk applies the condition of the SDK for a form elicitation.
func canAsk(caps *mcp.ClientCapabilities) bool {
	return caps != nil && caps.Elicitation != nil && (caps.Elicitation.Form != nil || caps.Elicitation.URL == nil)
}

// questionText puts the reasons first, so nothing past the cut of a long statement is hidden. The database
// name is quoted so a crafted one cannot add lines of its own to the question. A note follows the question.
func questionText(reasons []string, sql, database, note string) string {
	if r := []rune(sql); len(r) > maxSQLShown {
		sql = fmt.Sprintf("%s\n... (%d more characters omitted)", string(r[:maxSQLShown]), len(r)-maxSQLShown)
	}
	target := "the default database"
	if database != "" {
		target = strconv.Quote(database)
	}
	question := fmt.Sprintf("This statement cannot be undone (%s). Run it on %s?", strings.Join(reasons, ", "), target)
	if note != "" {
		question += " " + note
	}
	return question + "\n\n" + sql
}

// seal returns the state of a question about p, valid for confirmTTL.
func (c *confirmer) seal(ctx context.Context, p *mcp.CallToolParamsRaw) string {
	head := binary.BigEndian.AppendUint64(nil, uint64(c.now().Add(confirmTTL).Unix())) //nolint:gosec // after 1970
	head = append(head, make([]byte, headBytes-expiryBytes)...)
	_, _ = rand.Read(head[expiryBytes:]) // never fails
	return base64.RawURLEncoding.EncodeToString(append(head, c.mac(ctx, p, head)...))
}

// spend reports whether p carries a state sealed for the same call, not expired and not spent before.
// It spends the state.
func (c *confirmer) spend(ctx context.Context, p *mcp.CallToolParamsRaw) bool {
	state, err := base64.RawURLEncoding.DecodeString(p.RequestState)
	if err != nil || len(state) != headBytes+sha256.Size || !hmac.Equal(state[headBytes:], c.mac(ctx, p, state[:headBytes])) {
		return false
	}
	now, expires := c.now(), time.Unix(int64(binary.BigEndian.Uint64(state)), 0) //nolint:gosec // signed by this server
	if !now.Before(expires) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A sweep looks at every state, so it does not run on each call: a client can make many of them.
	if !now.Before(c.sweep) {
		c.sweep = now.Add(time.Minute)
		maps.DeleteFunc(c.spent, func(_ string, e time.Time) bool { return !now.Before(e) })
	}
	key := string(state) // the bytes, not the text: base64 has more than one text for them
	if _, ok := c.spent[key]; ok {
		return false
	}
	c.spent[key] = expires
	return true
}

// mac signs the tool, its arguments by value, the principal and the head of the state.
func (c *confirmer) mac(ctx context.Context, p *mcp.CallToolParamsRaw, head []byte) []byte {
	var args any = string(p.Arguments)
	d := json.NewDecoder(bytes.NewReader(p.Arguments))
	d.UseNumber() // keeps the digits of a number
	var decoded any
	if d.Decode(&decoded) == nil {
		args = decoded // a map marshals with its keys in order
	}
	h := hmac.New(sha256.New, c.key)
	// JSON keeps the fields apart: no value can end one and start the next.
	_ = json.NewEncoder(h).Encode([]any{p.Name, args, principal(ctx), head})
	return h.Sum(nil)
}
