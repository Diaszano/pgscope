package app

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/database"
)

const (
	openTimeout = 10 * time.Second
	slotTimeout = 30 * time.Second
)

// PoolsConfig configures Pools.
type PoolsConfig struct {
	MaxPools int
	Idle     time.Duration
}

type entryState int

const (
	opening   entryState = iota
	open                 // the only state in which the pool may be used
	abandoned            // the open failed or ran out of time, but Open has not returned
	closing
)

// entry is one database that takes a slot, from before Open until after Pool.Close.
type entry struct {
	name     string
	state    entryState
	pool     Pool // set once, before the state becomes open or closing
	cancel   context.CancelFunc
	leases   int
	lastUsed time.Time
	revoked  bool // no longer eligible: close it when the last lease ends
	retired  time.Time
	roomFor  string // the database that waits for the slot of this closing entry
}

// call is what the sessions of one operation share. The mutex of Pools guards it.
type call struct {
	leases   int
	lastHeld time.Time // when one of its leases last ended
}

// Pools keeps at most one pool per database and MaxPools in total. It is safe
// for concurrent use.
type Pools struct {
	cfg  PoolsConfig
	dir  *Directory
	conn Connector
	now  func() time.Time

	mu          sync.Mutex // never held during Open, Close or a session
	entries     map[string]*entry
	unavailable map[string]bool // databases whose last open failed
	changed     chan struct{}   // closed and replaced when a waiter may be able to go on
	closed      bool
}

// NewPools returns Pools that reads time from now.
func NewPools(c PoolsConfig, d *Directory, conn Connector, now func() time.Time) *Pools {
	return &Pools{
		cfg: c, dir: d, conn: conn, now: now,
		entries: map[string]*entry{}, unavailable: map[string]bool{}, changed: make(chan struct{}),
	}
}

// WithSession runs fn in a session of the requested database (empty means the
// default). The pool stays open until fn and its transaction end.
func (p *Pools) WithSession(ctx context.Context, database string, o SessionOptions, fn func(context.Context, Session) error) error {
	return p.withSession(ctx, &call{}, database, o, fn)
}

func (p *Pools) withSession(ctx context.Context, c *call, database string, o SessionOptions, fn func(context.Context, Session) error) error {
	return p.withPool(ctx, c, database, func(pool Pool) error { return pool.WithSession(ctx, o, fn) })
}

// withPool runs fn with the open pool of the database, which stays open until fn returns.
func (p *Pools) withPool(ctx context.Context, c *call, database string, fn func(Pool) error) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrDatabaseUnavailable()
	}
	name, eligible, err := p.dir.Authorize(ctx, database)
	p.mu.Lock()
	if e := p.entries[name]; err == nil && e != nil {
		e.lastUsed = p.now() // the sweep must not close the pool this call wants
	}
	if eligible != nil {
		p.sweep(eligible)
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	e, err := p.lease(ctx, c, name)
	if err != nil {
		return err
	}
	defer p.release(c, e)
	return fn(e.pool)
}

// List returns the eligible databases with the state of their pools. It never opens one.
func (p *Pools) List(ctx context.Context, refresh bool) ([]DatabaseInfo, error) {
	infos, err := p.dir.List(ctx, refresh)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(infos))
	for i, in := range infos {
		if in.Name != nil {
			names[i] = *in.Name
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweep(names)
	for i, n := range names {
		if e := p.entries[n]; e != nil && e.state == open {
			infos[i].ConnectionState = database.Connected
		} else if p.unavailable[n] {
			infos[i].ConnectionState = database.Unavailable
		}
	}
	return infos, nil
}

// Close refuses new calls and waits for the active ones until ctx ends. Then it
// closes the remaining pools without waiting for them.
func (p *Pools) Close(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, e := range p.entries {
		e.cancel()
		p.retireIfUnwanted(e)
	}
	p.notify()
	for len(p.entries) > 0 {
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		p.mu.Lock()
		if ctx.Err() != nil {
			for _, e := range p.entries {
				if e.state == open {
					p.retire(e)
				}
			}
			return
		}
	}
}

// lease returns an open entry with one lease counted for the caller. It gives up
// waiting for a slot after slotTimeout, counted again from when c last held one.
func (p *Pools) lease(ctx context.Context, c *call, name string) (*entry, error) {
	limit := time.NewTimer(slotTimeout)
	defer limit.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrDatabaseUnavailable()
		}
		e := p.reserve(ctx, name)
		if e != nil {
			c.leases++
		}
		busy, changed := p.entries[name] != nil, p.changed
		p.mu.Unlock()
		if e != nil {
			return e, p.waitOpen(ctx, c, e)
		}
		select {
		case <-changed:
		case <-ctx.Done():
		case <-limit.C:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if busy { // its own old pool is stuck: slots may well be free
				return nil, ErrDatabaseUnavailable()
			}
			left := p.slotTimeLeft(c)
			if left <= 0 {
				return nil, ErrPoolCapacity()
			}
			limit.Reset(left)
		}
	}
}

// slotTimeLeft returns how long a caller whose limit ended may still wait for a slot.
func (p *Pools) slotTimeLeft(c *call) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.leases > 0 {
		return slotTimeout
	}
	return slotTimeout - p.now().Sub(c.lastHeld)
}

// waitOpen waits for a leased entry to open. On error the lease is returned.
func (p *Pools) waitOpen(ctx context.Context, c *call, e *entry) error {
	for {
		p.mu.Lock()
		state, changed := e.state, p.changed
		p.mu.Unlock()
		err := ctx.Err()
		if err == nil && state == open {
			return nil
		}
		if err == nil && state != opening {
			err = ErrDatabaseUnavailable()
		}
		if err != nil {
			p.release(c, e)
			return err
		}
		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
}

// The methods below, except release, run with mu held.

// reserve counts a lease on the entry of the database, and starts to open it if
// there is a free slot. It returns nil when the caller has to wait.
func (p *Pools) reserve(ctx context.Context, name string) *entry {
	e := p.entries[name]
	if e == nil {
		if len(p.entries) >= p.cfg.MaxPools {
			p.makeRoom(name)
			return nil
		}
		e = &entry{name: name}
		p.entries[name] = e
		p.open(ctx, e)
	}
	if e.state != opening && e.state != open {
		return nil
	}
	e.leases++
	return e
}

// makeRoom sees that one pool is closing on behalf of the database. All its
// callers share that slot: otherwise each one would evict a pool.
func (p *Pools) makeRoom(name string) {
	var spare, idle *entry
	for _, e := range p.entries {
		switch {
		case e.state == closing && p.now().Sub(e.retired) >= slotTimeout: // stuck: do not count on its slot
		case e.state == closing && e.roomFor == name:
			return
		case e.state == closing && e.roomFor == "":
			spare = e
		case e.state == open && e.leases == 0 && (idle == nil || e.lastUsed.Before(idle.lastUsed)):
			idle = e
		}
	}
	if spare == nil && idle != nil {
		spare = idle
		p.retire(spare)
	}
	if spare != nil {
		spare.roomFor = name
	}
}

// open runs Connector.Open detached from the caller: one cancellation must not
// fail the others.
func (p *Pools) open(ctx context.Context, e *entry) {
	ctx, e.cancel = context.WithTimeout(context.WithoutCancel(ctx), openTimeout)
	// Open may ignore its context, so the callers do not depend on its return.
	stop := context.AfterFunc(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.abandon(e)
	})
	go func() {
		pool := p.tryOpen(ctx, e.name)
		p.mu.Lock()
		defer p.mu.Unlock()
		defer p.notify()
		stop()
		if pool == nil || ctx.Err() != nil { // also after Close, which cancels ctx
			p.abandon(e)
		}
		e.cancel()
		e.pool = pool
		switch {
		case pool == nil:
			delete(p.entries, e.name)
		case e.state == abandoned:
			p.retire(e)
		default:
			e.state, e.lastUsed = open, p.now()
			delete(p.unavailable, e.name)
		}
	}()
}

// tryOpen returns nil on failure. The cause is dropped, even from a panic: it may carry secrets.
func (p *Pools) tryOpen(ctx context.Context, name string) (pool Pool) {
	defer func() {
		if recover() != nil {
			pool = nil
		}
	}()
	pool, err := p.conn.Open(ctx, name)
	if err != nil {
		return nil
	}
	return pool
}

// abandon fails every caller that waits for the open. The entry keeps its slot
// until Open returns, because a live pool may still come out of it.
func (p *Pools) abandon(e *entry) {
	if e.state == opening {
		e.state = abandoned
		p.unavailable[e.name] = true
		p.notify()
	}
}

func (p *Pools) release(c *call, e *entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e.leases--
	c.leases--
	e.lastUsed = p.now()
	c.lastHeld = e.lastUsed
	p.retireIfUnwanted(e)
	if e.leases == 0 {
		p.notify()
	}
}

// sweep closes the idle pools that expired or whose database is not eligible.
func (p *Pools) sweep(eligible []string) {
	now := p.now()
	for _, e := range p.entries {
		e.revoked = !slices.Contains(eligible, e.name)
		if p.retireIfUnwanted(e); e.state == open && e.leases == 0 && now.Sub(e.lastUsed) > p.cfg.Idle {
			p.retire(e)
		}
	}
}

func (p *Pools) retireIfUnwanted(e *entry) {
	if e.state == open && e.leases == 0 && (e.revoked || p.closed) {
		p.retire(e)
	}
}

// retire closes the pool in the background. The entry keeps its slot until that ends.
func (p *Pools) retire(e *entry) {
	e.state, e.retired = closing, p.now()
	go func() {
		defer func() {
			_ = recover() // the slot must come back, and the value may carry secrets
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.entries, e.name)
			p.notify()
		}()
		e.pool.Close()
	}()
}

func (p *Pools) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}
