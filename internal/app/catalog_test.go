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

// fakeCatalog finds the details only in the database "main", and three schemas and objects in each.
// With gate, the objects of "other" wait for it.
type fakeCatalog struct{ gate chan struct{} }

func (fakeCatalog) Schemas(context.Context, app.Session) ([]catalog.Schema, error) {
	return []catalog.Schema{{Name: "a"}, {Name: "b"}, {Name: "c"}}, nil
}

func (f fakeCatalog) Objects(ctx context.Context, s app.Session, _ string, _ catalog.ObjectType) ([]catalog.Object, error) {
	if f.gate != nil && s.(namedSession).name == "other" {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []catalog.Object{{Name: "a"}, {Name: "b"}, {Name: "c"}}, nil
}

func (fakeCatalog) Details(_ context.Context, s app.Session, schema, name string, t catalog.ObjectType) (*catalog.Details, error) {
	if s.(namedSession).name != "main" {
		return nil, nil
	}
	return &catalog.Details{Schema: schema, Name: name, Type: t}, nil
}

func newCatalog(t *testing.T, maxBytes int, f fakeCatalog) (*app.Catalog, *recorder) {
	t.Helper()
	r := &recorder{}
	dir := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, r, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, dir, r, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	return app.NewCatalog(pools, f, maxBytes), r
}

func TestCatalogDetailsNotFoundOnlyWhereMissing(t *testing.T) {
	c, _ := newCatalog(t, 1<<20, fakeCatalog{})
	got, err := c.Details(t.Context(), []string{"main", "other"}, "public", "t", catalog.TypeTable, detailsCost(0))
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
	c, r := newCatalog(t, 1<<20, fakeCatalog{})
	ctx := t.Context()
	if _, err := c.Schemas(ctx, nil, schemaCost); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Objects(ctx, nil, "public", catalog.TypeView, objectCost); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Details(ctx, nil, "public", "t", catalog.TypeTable, detailsCost(0)); err != nil {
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

// Each item costs 10 bytes; a database keeps 1024 bytes of its share for the rest of the envelope.
func schemaCost(catalog.Schema) int { return 10 }

func objectCost(catalog.Object) int { return 10 }

func detailsCost(n int) func(catalog.Details) int { return func(catalog.Details) int { return n } }

func assertTooLarge(t *testing.T, err error) {
	t.Helper()
	if fe, ok := err.(*fault.Error); !ok || fe.Code != "RESULT_TOO_LARGE" || fe.Retryable || //nolint:errorlint // public errors wrap nothing
		fe.Message != "The query result exceeds the response size limit." {
		t.Errorf("got %#v", err)
	}
}

func TestCatalogListsKeepWhatFitsInTheShareOfEachDatabase(t *testing.T) {
	c, _ := newCatalog(t, 2*(1024+25), fakeCatalog{})
	two, err := c.Schemas(t.Context(), []string{"main", "other", "main"}, schemaCost)
	if err != nil || len(two) != 2 {
		t.Fatalf("got %+v, %v", two, err)
	}
	for _, o := range two {
		if names := len(o.Data.Items); o.Err != nil || names != 2 || cap(o.Data.Items) != 2 || !o.Data.Truncated {
			t.Errorf("%s: %+v, capacity %d", o.Database, o, cap(o.Data.Items))
		}
	}
	one, err := c.Objects(t.Context(), []string{"main"}, "public", catalog.TypeTable, objectCost)
	if err != nil || len(one[0].Data.Items) != 3 || one[0].Data.Truncated {
		t.Errorf("got %+v, %v", one, err)
	}
}

func TestCatalogDetailsOverTheShareAreTooLarge(t *testing.T) {
	c, _ := newCatalog(t, 1024+100, fakeCatalog{})
	got, err := c.Details(t.Context(), nil, "public", "t", catalog.TypeTable, detailsCost(101))
	if err != nil {
		t.Fatal(err)
	}
	assertTooLarge(t, got[0].Err)
	if got, err = c.Details(t.Context(), nil, "public", "t", catalog.TypeTable, detailsCost(100)); err != nil || got[0].Err != nil {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestCatalogLimitBelowTheEnvelopeGivesAnEmptyShare(t *testing.T) {
	c, _ := newCatalog(t, 1, fakeCatalog{})
	got, err := c.Schemas(t.Context(), []string{"main", "other"}, func(catalog.Schema) int { return 0 })
	if err != nil || len(got[0].Data.Items) != 3 {
		t.Errorf("free items: %+v, %v", got, err)
	}
	got, err = c.Schemas(t.Context(), nil, schemaCost)
	if err != nil || len(got[0].Data.Items) != 0 || !got[0].Data.Truncated {
		t.Errorf("got %+v, %v", got, err)
	}
	details, err := c.Details(t.Context(), nil, "public", "t", catalog.TypeTable, detailsCost(1))
	if err != nil {
		t.Fatal(err)
	}
	assertTooLarge(t, details[0].Err)
}

// The list of one database is cut while another is still reading: it does not wait in memory for the slowest.
func TestCatalogCutsEachDatabaseBeforeTheOthersEnd(t *testing.T) {
	gate := make(chan struct{})
	c, _ := newCatalog(t, 1<<20, fakeCatalog{gate: gate})
	var once sync.Once
	cost := func(catalog.Object) int {
		once.Do(func() { close(gate) })
		return 10
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got, err := c.Objects(ctx, []string{"main", "other"}, "public", catalog.TypeTable, cost); err != nil || got[1].Err != nil {
		t.Errorf("got %+v, %v", got, err)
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
