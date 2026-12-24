package app

import (
	"context"
	"sync"
)

// admission limits the bounded queries that run at the same time in each database. It is safe for concurrent use.
type admission struct {
	limit int
	mu    sync.Mutex
	slots map[string]chan struct{} // one per authorized name, so it stays as small as the list of databases
}

func newAdmission(limit int) *admission {
	return &admission{limit: limit, slots: map[string]chan struct{}{}}
}

// enter waits for a slot of the database until ctx ends. The caller must call the returned function to leave.
func (a *admission) enter(ctx context.Context, database string) (func(), error) {
	a.mu.Lock()
	slots := a.slots[database]
	if slots == nil {
		slots = make(chan struct{}, a.limit)
		a.slots[database] = slots
	}
	a.mu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
