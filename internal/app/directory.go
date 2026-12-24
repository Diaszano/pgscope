// Package app holds the use cases of pgscope.
package app

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	maxStaleGrace         = 300 * time.Second
	discoveryTimeout      = 10 * time.Second
	forcedRefreshInterval = 5 * time.Second
)

// Discoverer lists the databases the server can see.
type Discoverer interface {
	Discover(ctx context.Context) ([]string, error)
}

// DatabaseInfo describes one database for the list_databases tool.
type DatabaseInfo struct {
	Name            *string // nil when the URI does not name the database
	IsDefault       bool
	ConnectionState database.State
	CatalogStale    bool
}

// DirectoryConfig configures a Directory.
type DirectoryConfig struct {
	AutoDiscover bool
	Default      string
	Filter       database.Filter
	TTL          time.Duration
}

// flight is one discovery shared by every caller that arrives while it runs.
// Its result is final once done is closed.
type flight struct {
	done  chan struct{}
	names []string
	stale bool
	err   error
}

// Directory serves the list of eligible databases from a cache that refreshes
// through a single shared discovery. It is safe for concurrent use.
type Directory struct {
	cfg  DirectoryConfig
	disc Discoverer
	now  func() time.Time

	mu         sync.Mutex // never held while discovering
	names      []string
	loaded     bool
	expiresAt  time.Time
	lastForced time.Time
	forcedOnce bool
	inflight   *flight
}

// NewDirectory returns a Directory that reads time from now.
func NewDirectory(cfg DirectoryConfig, d Discoverer, now func() time.Time) *Directory {
	return &Directory{cfg: cfg, disc: d, now: now}
}

// List returns the eligible databases. With refresh it forces a new discovery,
// at most once every 5 seconds. The result is a fresh slice on every call.
func (d *Directory) List(ctx context.Context, refresh bool) ([]DatabaseInfo, error) {
	if !d.cfg.AutoDiscover {
		var name *string
		if d.cfg.Default != "" {
			n := d.cfg.Default
			name = &n
		}
		return []DatabaseInfo{{Name: name, IsDefault: true, ConnectionState: database.NotConnected}}, nil
	}
	// A caller that is already gone must not use the refresh window or start work.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	d.mu.Lock()
	now := d.now()
	windowOpen := refresh && (!d.forcedOnce || now.Sub(d.lastForced) >= forcedRefreshInterval)
	if windowOpen {
		d.lastForced, d.forcedOnce = now, true
	}
	f := d.inflight
	// A closed window still joins a running discovery; otherwise it serves the cache.
	if !windowOpen && (!refresh || f == nil) && d.loaded && now.Before(d.expiresAt) {
		infos := d.infos(d.names, false)
		d.mu.Unlock()
		return infos, nil
	}
	if f == nil {
		f = &flight{done: make(chan struct{})}
		d.inflight = f
		// Detached from the caller: one cancellation must not fail the others.
		go d.run(context.WithoutCancel(ctx), f)
	}
	d.mu.Unlock()

	select {
	case <-f.done:
		if f.err != nil {
			return nil, f.err
		}
		return d.infos(f.names, f.stale), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Authorize resolves the requested database (empty means the default) and
// returns every name it may use now. An unknown name forces one refresh, which
// List already limits to once every 5 seconds. A refusal after discovery also
// returns the eligible names.
func (d *Directory) Authorize(ctx context.Context, requested string) (name string, eligible []string, err error) {
	names, eligible, errs := d.AuthorizeAll(ctx, []string{requested})
	if errs[0] != nil {
		return "", eligible, errs[0]
	}
	return names[0], eligible, nil
}

// AuthorizeAll resolves each name (empty means the default). errs has one entry per name.
// It lists the databases once, and refreshes at most once if a name is missing.
// A refused name comes back as requested. eligible is nil when the last listing failed,
// and, without discovery, when every name is refused.
func (d *Directory) AuthorizeAll(ctx context.Context, requested []string) (names []string, eligible []string, errs []error) {
	names, errs = make([]string, len(requested)), make([]error, len(requested))
	for i, name := range requested {
		names[i], errs[i] = cmp.Or(name, d.cfg.Default), errDatabaseNotAvailable()
	}
	if !d.cfg.AutoDiscover {
		for i, name := range names {
			if name == d.cfg.Default {
				eligible, errs[i] = []string{name}, nil
			}
		}
		return names, eligible, errs
	}
	for _, refresh := range []bool{false, true} {
		infos, err := d.List(ctx, refresh)
		if err != nil {
			for i := range errs {
				if errs[i] != nil { // a name that the first listing had stays authorized
					errs[i] = err
				}
			}
			return names, nil, errs
		}
		eligible = make([]string, 0, len(infos))
		for _, in := range infos {
			eligible = append(eligible, *in.Name)
		}
		missing := false
		for i, name := range names {
			errs[i] = nil
			if !slices.Contains(eligible, name) {
				errs[i], missing = errDatabaseNotAvailable(), true
			}
		}
		if !missing {
			break
		}
	}
	return names, eligible, errs
}

// errDatabaseNotAvailable never carries the requested name: it may be a connection string.
func errDatabaseNotAvailable() error {
	return fault.New("DATABASE_NOT_ALLOWED", "The requested database is not available.", false)
}

type outcome struct {
	names []string
	ok    bool
}

// run performs the discovery and publishes its final result in one critical
// section. The limit is enforced here because a Discoverer may ignore its context.
func (d *Directory) run(base context.Context, f *flight) {
	ctx, cancel := context.WithTimeout(base, discoveryTimeout)
	defer cancel()
	res := make(chan outcome, 1) // buffered so a late Discoverer can still exit
	go func() {
		defer func() {
			if recover() != nil { // the panic value may carry secrets: drop it
				res <- outcome{}
			}
		}()
		names, err := d.disc.Discover(ctx)
		res <- outcome{names: names, ok: err == nil}
	}()
	var out outcome
	select {
	case out = <-res:
	case <-ctx.Done():
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	defer close(f.done)
	defer func() { d.inflight = nil }()
	now := d.now()
	if out.ok {
		eligible := d.cfg.Filter.Eligible(out.names)
		if def := d.cfg.Default; def != "" && !slices.Contains(eligible, def) {
			// Without the name: it may be a connection string pasted by mistake.
			f.err = fault.New("DATABASE_NOT_ALLOWED", "The default database is not eligible", false)
			return
		}
		d.names, d.loaded, d.expiresAt = eligible, true, now.Add(d.cfg.TTL)
		f.names = eligible
		return
	}
	// Fixed message: driver errors can embed the URI or password.
	f.err = fault.New("DATABASE_UNAVAILABLE", "Database discovery is unavailable", true)
	if d.loaded && !now.After(d.expiresAt.Add(min(maxStaleGrace, 2*d.cfg.TTL))) {
		f.names, f.stale, f.err = d.names, true, nil
	}
}

func (d *Directory) infos(names []string, stale bool) []DatabaseInfo {
	out := make([]DatabaseInfo, len(names))
	for i, n := range names {
		out[i] = DatabaseInfo{Name: &n, IsDefault: n == d.cfg.Default, ConnectionState: database.NotConnected, CatalogStale: stale}
	}
	return out
}
