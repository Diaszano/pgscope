// Package app holds the use cases of pgscope.
package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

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

// Directory serves the list of eligible databases from a cache that refreshes
// through a single shared discovery. It is safe for concurrent use.
type Directory struct {
	cfg  DirectoryConfig
	disc Discoverer
	now  func() time.Time
	sf   singleflight.Group

	mu          sync.Mutex // never held while discovering
	names       []string
	loaded      bool
	expiresAt   time.Time
	lastForced  time.Time
	forcedOnce  bool
	discovering bool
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
			name = &d.cfg.Default
		}
		return []DatabaseInfo{{Name: name, IsDefault: true, ConnectionState: database.NotConnected}}, nil
	}
	if names, ok := d.cached(refresh); ok {
		return d.infos(names, false), nil
	}

	select {
	case res := <-d.sf.DoChan("discover", d.discover):
		if res.Err == nil {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.infos(d.names, false), nil
		}
		if fe := new(fault.Error); errors.As(res.Err, &fe) && fe.Code == codeUnavailable {
			return d.stale(res.Err)
		}
		return nil, res.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

const codeUnavailable = "DATABASE_UNAVAILABLE"

// cached reports whether the cache can answer, and applies the forced refresh window.
func (d *Directory) cached(refresh bool) ([]string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if refresh {
		if !d.forcedOnce || now.Sub(d.lastForced) >= forcedRefreshInterval {
			d.lastForced, d.forcedOnce = now, true
			return nil, false
		}
		// Window closed: join a discovery already running, otherwise serve the cache.
		refresh = d.discovering
	}
	if d.loaded && !refresh && now.Before(d.expiresAt) {
		return d.names, true
	}
	return nil, false
}

// stale serves the old list during the grace period after a failed discovery.
func (d *Directory) stale(cause error) ([]DatabaseInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	grace := min(maxStaleGrace, 2*d.cfg.TTL)
	if !d.loaded || d.now().After(d.expiresAt.Add(grace)) {
		return nil, cause
	}
	return d.infos(d.names, true), nil
}

// discover runs once for all concurrent callers. It must not take its
// context from any caller, so one cancellation cannot fail the others.
func (d *Directory) discover() (any, error) {
	d.mu.Lock()
	d.discovering = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.discovering = false
		d.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), discoveryTimeout)
	defer cancel()
	found, err := d.disc.Discover(ctx)
	if err != nil {
		// Fixed message: driver errors can embed the URI or password.
		return nil, fault.New(codeUnavailable, "Database discovery is unavailable", true)
	}
	eligible := d.cfg.Filter.Eligible(found)
	if def := d.cfg.Default; def != "" && !slices.Contains(eligible, def) {
		return nil, fault.New("DATABASE_NOT_ALLOWED", `Default database "`+def+`" is not eligible`, false)
	}
	d.mu.Lock()
	d.names, d.loaded, d.expiresAt = eligible, true, d.now().Add(d.cfg.TTL)
	d.mu.Unlock()
	return nil, nil
}

func (d *Directory) infos(names []string, stale bool) []DatabaseInfo {
	out := make([]DatabaseInfo, len(names))
	for i, n := range names {
		out[i] = DatabaseInfo{Name: &n, IsDefault: n == d.cfg.Default, ConnectionState: database.NotConnected, CatalogStale: stale}
	}
	return out
}
