package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// cursorState is what a cursor remembers of its query: everything needed to read the next page.
type cursorState struct {
	query     Pageable
	names     access.Names // checked again on every page: the catalog may change between them
	database  string       // the resolved name, authorized again on every page
	principal string
	mode      string // "offset" or "keyset"
	maxRows   int
	timeout   time.Duration
	pageSize  int
	total     int     // rows returned so far
	offset    int     // offset mode
	last      *string // keyset mode: PostgreSQL text of the last key returned
}

// reservation is the right of one caller to read the next page of a cursor.
type reservation struct {
	key   [sha256.Size]byte
	state cursorState
}

type cursorEntry struct {
	state   cursorState
	expires time.Time
	held    *reservation
	issued  uint64 // order of issue: the oldest unreserved entry is evicted first
}

// cursors keeps the cursors in memory, by the SHA-256 of their tokens. A token is used once: reserving it
// excludes other callers, a successful page consumes it, and a failed one releases it until it expires. It is
// safe for concurrent use.
type cursors struct {
	ttl      time.Duration
	capacity int
	now      func() time.Time

	mu      sync.Mutex
	entries map[[sha256.Size]byte]*cursorEntry
	issued  uint64
}

func newCursors(ttl time.Duration, capacity int, now func() time.Time) *cursors {
	return &cursors{ttl: ttl, capacity: capacity, now: now, entries: map[[sha256.Size]byte]*cursorEntry{}}
}

func errCursorInvalid() *fault.Error {
	return fault.New("CURSOR_INVALID", "The query cursor is invalid.", false)
}

func errCursorExpired() *fault.Error {
	return fault.New("CURSOR_EXPIRED", "The query cursor has expired.", false)
}

// issue stores s and returns its token.
func (c *cursors) issue(s cursorState) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.add(s, nil)
}

// add stores s, in place of the entry of replacing when it is not nil.
func (c *cursors) add(s cursorState, replacing *[sha256.Size]byte) (string, error) {
	now := c.now()
	for key, e := range c.entries {
		if !e.expires.After(now) && (replacing == nil || key != *replacing) {
			delete(c.entries, key)
		}
	}
	evict := replacing
	if replacing == nil && len(c.entries) >= c.capacity {
		var oldest *cursorEntry
		for key, e := range c.entries {
			if e.held == nil && (oldest == nil || e.issued < oldest.issued) {
				oldest, evict = e, &key
			}
		}
		if oldest == nil {
			return "", fault.New("CURSOR_BUSY", "The query cursor store is busy.", true)
		}
	}
	var random [32]byte
	_, _ = rand.Read(random[:]) // never fails
	token := base64.RawURLEncoding.EncodeToString(random[:])
	if evict != nil {
		delete(c.entries, *evict)
	}
	c.issued++
	c.entries[sha256.Sum256([]byte(token))] = &cursorEntry{state: s, expires: now.Add(c.ttl), issued: c.issued}
	return token, nil
}

// entry returns the live entry of key; an expired one is removed.
func (c *cursors) entry(key [sha256.Size]byte) (*cursorEntry, error) {
	e := c.entries[key]
	if e == nil {
		return nil, errCursorInvalid()
	}
	if !e.expires.After(c.now()) {
		delete(c.entries, key)
		return nil, errCursorExpired()
	}
	return e, nil
}

// reserve gives the caller the cursor of token until commit or release.
func (c *cursors) reserve(token, principal string) (*reservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	e, err := c.entry(key)
	if err != nil {
		return nil, err
	}
	if e.state.principal != principal {
		return nil, errCursorInvalid()
	}
	if e.held != nil {
		return nil, fault.New("CURSOR_BUSY", "The query cursor is already in use.", true)
	}
	e.held = &reservation{key: key, state: e.state}
	return e.held, nil
}

// commit consumes the cursor of r and, when next is not nil, returns the token of the next page.
func (c *cursors) commit(r *reservation, next *cursorState) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, err := c.entry(r.key)
	if err != nil {
		return "", err
	}
	if e.held != r {
		return "", errCursorInvalid()
	}
	if next == nil {
		delete(c.entries, r.key)
		return "", nil
	}
	return c.add(*next, &r.key)
}

// release lets the cursor of r be reserved again, until it expires as it would have.
func (c *cursors) release(r *reservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[r.key]; e != nil && e.held == r {
		e.held = nil
	}
}
