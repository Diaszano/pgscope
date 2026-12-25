package app

import (
	"crypto/sha256"
	"errors"
	"reflect"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

func newTestCursors(capacity int) (*cursors, *testClock) {
	clock := &testClock{now: time.Unix(1000, 0)}
	return newCursors(300*time.Second, capacity, clock.Now), clock
}

var aliceState = cursorState{
	query: Pageable{SQL: "SELECT id FROM private_items ORDER BY id", Key: "id"}, database: "private_database",
	principal: "alice", mode: "offset", maxRows: 250, timeout: 10 * time.Second, pageSize: 100,
}

func faultCode(err error) string {
	if f, ok := errors.AsType[*fault.Error](err); ok {
		return f.Code
	}
	return "not a fault: " + err.Error()
}

func mustIssue(t *testing.T, c *cursors, s cursorState) string {
	t.Helper()
	token, err := c.issue(s)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func mustReserve(t *testing.T, c *cursors, token string) *reservation {
	t.Helper()
	r, err := c.reserve(token, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || faultCode(err) != want {
		t.Errorf("err = %v, want %s", err, want)
	}
}

func TestCursorTokensAreRandomAndStoredByDigest(t *testing.T) {
	c, _ := newTestCursors(100)
	seen := map[string]bool{}
	for range 11 {
		token := mustIssue(t, c, aliceState)
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(token) {
			t.Errorf("token %q", token)
		}
		if c.entries[sha256.Sum256([]byte(token))] == nil {
			t.Error("the entry is not stored by the digest of the token")
		}
		seen[token] = true
	}
	if len(seen) != 11 {
		t.Errorf("%d distinct tokens of 11", len(seen))
	}
}

func TestCursorExpiryEvictionAndCapacity(t *testing.T) {
	c, clock := newTestCursors(100)
	token := mustIssue(t, c, aliceState)
	clock.now = clock.now.Add(300*time.Second - time.Millisecond)
	c.release(mustReserve(t, c, token))
	clock.now = clock.now.Add(time.Millisecond)
	_, err := c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_EXPIRED")

	tokens := make([]string, 101)
	for i := range tokens {
		tokens[i] = mustIssue(t, c, aliceState)
	}
	if len(c.entries) != 100 {
		t.Errorf("%d entries", len(c.entries))
	}
	_, err = c.reserve(tokens[0], "alice")
	wantCode(t, err, "CURSOR_INVALID")
	if r := mustReserve(t, c, tokens[100]); !reflect.DeepEqual(r.state, aliceState) {
		t.Errorf("state = %+v", r.state)
	}
	_, err = c.reserve("not-a-cursor", "alice")
	wantCode(t, err, "CURSOR_INVALID")
}

func TestCursorIsReservedByOneCallerAtATime(t *testing.T) {
	c, _ := newTestCursors(100)
	token := mustIssue(t, c, aliceState)
	var wg sync.WaitGroup
	results := make([]error, 2)
	reservations := make([]*reservation, 2)
	for i := range results {
		wg.Go(func() { reservations[i], results[i] = c.reserve(token, "alice") })
	}
	wg.Wait()
	won := 0
	if results[1] == nil {
		won = 1
	}
	wantCode(t, results[1-won], "CURSOR_BUSY")
	next := aliceState
	next.offset, next.total = 100, 100
	successor, err := c.commit(reservations[won], &next)
	if err != nil || successor == token {
		t.Fatalf("successor %q, %v", successor, err)
	}
	if r := mustReserve(t, c, successor); !reflect.DeepEqual(r.state, next) {
		t.Errorf("state = %+v", r.state)
	}
	_, err = c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_INVALID")
	_, err = c.commit(reservations[won], &next)
	wantCode(t, err, "CURSOR_INVALID")
}

func TestCursorBelongsToItsPrincipal(t *testing.T) {
	c, _ := newTestCursors(100)
	token := mustIssue(t, c, aliceState)
	_, err := c.reserve(token, "bob")
	wantCode(t, err, "CURSOR_INVALID")
	_, err = c.reserve(token, "")
	wantCode(t, err, "CURSOR_INVALID")
	if token, err := c.commit(mustReserve(t, c, token), nil); token != "" || err != nil {
		t.Errorf("commit = %q, %v", token, err)
	}
	stdio := aliceState
	stdio.principal = ""
	token = mustIssue(t, c, stdio)
	_, err = c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_INVALID")
	other, _ := newTestCursors(100)
	_, err = other.reserve(token, "")
	wantCode(t, err, "CURSOR_INVALID")
	if _, err := c.reserve(token, ""); err != nil {
		t.Error(err)
	}
}

func TestCursorReleaseKeepsExpiryAndIgnoresStaleReservations(t *testing.T) {
	c, clock := newTestCursors(100)
	token := mustIssue(t, c, aliceState)
	stale := mustReserve(t, c, token)
	c.release(stale)
	retry := mustReserve(t, c, token)
	c.release(stale)
	_, err := c.commit(stale, &aliceState)
	wantCode(t, err, "CURSOR_INVALID")
	_, err = c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_BUSY")
	clock.now = clock.now.Add(300 * time.Second)
	c.release(retry)
	_, err = c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_EXPIRED")
}

func TestCursorCommitOfAForgedReservationFails(t *testing.T) {
	c, _ := newTestCursors(100)
	token := mustIssue(t, c, aliceState)
	r := mustReserve(t, c, token)
	forged := *r
	_, err := c.commit(&forged, nil)
	wantCode(t, err, "CURSOR_INVALID")
	if _, err := c.commit(r, nil); err != nil {
		t.Error(err)
	}
	_, err = c.reserve(token, "alice")
	wantCode(t, err, "CURSOR_INVALID")
}

func TestExpiredReservationCannotIssueASuccessor(t *testing.T) {
	c, clock := newTestCursors(100)
	r := mustReserve(t, c, mustIssue(t, c, aliceState))
	clock.now = clock.now.Add(300 * time.Second)
	next := aliceState
	next.offset = 100
	_, err := c.commit(r, &next)
	wantCode(t, err, "CURSOR_EXPIRED")
	if len(c.entries) != 0 {
		t.Errorf("%d entries", len(c.entries))
	}
}

func TestCursorEvictionSparesReservedCursors(t *testing.T) {
	c, _ := newTestCursors(100)
	tokens := make([]string, 100)
	for i := range tokens {
		tokens[i] = mustIssue(t, c, aliceState)
	}
	r := mustReserve(t, c, tokens[0])
	newest := mustIssue(t, c, aliceState)
	if len(c.entries) != 100 {
		t.Errorf("%d entries", len(c.entries))
	}
	_, err := c.reserve(tokens[1], "alice")
	wantCode(t, err, "CURSOR_INVALID")
	if _, err := c.commit(r, nil); err != nil {
		t.Error(err)
	}
	mustReserve(t, c, newest)
}

func TestFullyReservedStoreIsBusy(t *testing.T) {
	c, _ := newTestCursors(100)
	tokens := make([]string, 100)
	reservations := make([]*reservation, 100)
	for i := range tokens {
		tokens[i] = mustIssue(t, c, aliceState)
		reservations[i] = mustReserve(t, c, tokens[i])
	}
	_, err := c.issue(aliceState)
	if f, ok := errors.AsType[*fault.Error](err); !ok || f.Code != "CURSOR_BUSY" || !f.Retryable {
		t.Errorf("issue = %v", err)
	}
	next := aliceState
	next.offset = 100
	successor, err := c.commit(reservations[0], &next) // replaces its own slot
	if err != nil || len(c.entries) != 100 {
		t.Fatalf("commit = %v with %d entries", err, len(c.entries))
	}
	_, err = c.reserve(tokens[0], "alice")
	wantCode(t, err, "CURSOR_INVALID")
	if r := mustReserve(t, c, successor); !reflect.DeepEqual(r.state, next) {
		t.Errorf("state = %+v", r.state)
	}
	c.release(reservations[99])
	mustReserve(t, c, tokens[99])
}
