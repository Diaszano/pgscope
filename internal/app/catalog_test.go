package app_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// recorder is a Connector whose pools run fn with a session that tells the database it belongs to.
type recorder struct {
	mu   sync.Mutex
	opts []app.SessionOptions
}

type namedSession struct {
	app.Session
	name string
}

type recordedPool struct {
	app.Pool // only WithSession and Close are used
	r        *recorder
	name     string
}

func (*recorder) Discover(context.Context) ([]string, error) { return []string{"main", "other"}, nil }

func (r *recorder) Open(_ context.Context, name string) (app.Pool, error) {
	return recordedPool{r: r, name: name}, nil
}

func (p recordedPool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.r.mu.Lock()
	p.r.opts = append(p.r.opts, o)
	p.r.mu.Unlock()
	return fn(ctx, namedSession{name: p.name})
}

func (recordedPool) Close() {}

// fakeCatalog finds the details only in the database "main".
type fakeCatalog struct{}

func (fakeCatalog) Schemas(context.Context, app.Session) ([]catalog.Schema, error) { return nil, nil }

func (fakeCatalog) Objects(context.Context, app.Session, string, catalog.ObjectType) ([]catalog.Object, error) {
	return nil, nil
}

func (fakeCatalog) Details(_ context.Context, s app.Session, schema, name string, t catalog.ObjectType) (*catalog.Details, error) {
	if s.(namedSession).name != "main" {
		return nil, nil
	}
	return &catalog.Details{Schema: schema, Name: name, Type: t}, nil
}

func newCatalog(t *testing.T) (*app.Catalog, *recorder) {
	t.Helper()
	r := &recorder{}
	dir := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, r, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, dir, r, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return app.NewCatalog(pools, fakeCatalog{}), r
}

func TestCatalogDetailsNotFoundOnlyWhereMissing(t *testing.T) {
	c, _ := newCatalog(t)
	got, err := c.Details(t.Context(), []string{"main", "other"}, "public", "t", catalog.TypeTable)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].Err != nil || got[0].Data.Name != "t" {
		t.Errorf("main: %+v", got[0])
	}
	if fe, ok := got[1].Err.(*fault.Error); !ok || fe.Code != "OBJECT_NOT_FOUND" || fe.Retryable || //nolint:errorlint // public errors wrap nothing
		fe.Message != "The object was not found, or the database user cannot see it." {
		t.Errorf("other: %#v", got[1].Err)
	}
}

func TestCatalogSessionsAreReadOnlyAndBounded(t *testing.T) {
	c, r := newCatalog(t)
	ctx := t.Context()
	if _, err := c.Schemas(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Objects(ctx, nil, "public", catalog.TypeView); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Details(ctx, nil, "public", "t", catalog.TypeTable); err != nil {
		t.Fatal(err)
	}
	if len(r.opts) != 3 {
		t.Fatalf("got %d sessions", len(r.opts))
	}
	for _, o := range r.opts {
		if o != (app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}) {
			t.Errorf("got %+v", o)
		}
	}
}

func TestParseObjectType(t *testing.T) {
	for in, want := range map[string]catalog.ObjectType{"": catalog.TypeTable, "table": catalog.TypeTable, "view": catalog.TypeView, "sequence": catalog.TypeSequence, "extension": catalog.TypeExtension} {
		if got, err := catalog.ParseObjectType(in); err != nil || got != want {
			t.Errorf("%q = %q, %v", in, got, err)
		}
	}
	_, err := catalog.ParseObjectType("secret-value")
	fe, ok := err.(*fault.Error) //nolint:errorlint // public errors wrap nothing
	if !ok || fe.Code != "INVALID_OBJECT_TYPE" || fe.Retryable || strings.Contains(fe.Message, "secret-value") ||
		fe.Message != "Unsupported object type; use one of: table, view, sequence, extension." {
		t.Errorf("got %#v", err)
	}
}
