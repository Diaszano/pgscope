package app

import (
	"context"
	"slices"

	"github.com/Diaszano/pgscope/internal/domain/catalog"
)

// CatalogReader reads the catalog in a session. Details returns nil when nothing was found.
type CatalogReader interface {
	Schemas(ctx context.Context, s Session) ([]catalog.Schema, error)
	Objects(ctx context.Context, s Session, schema string, t catalog.ObjectType) ([]catalog.Object, error)
	Details(ctx context.Context, s Session, schema, name string, t catalog.ObjectType) (*catalog.Details, error)
}

// Catalog reads the catalog of several databases in one call.
type Catalog struct {
	pools    *Pools
	reader   CatalogReader
	maxBytes int
}

// NewCatalog returns a Catalog that borrows sessions from p. maxBytes limits the response of a call.
func NewCatalog(p *Pools, r CatalogReader, maxBytes int) *Catalog {
	return &Catalog{pools: p, reader: r, maxBytes: maxBytes}
}

// List is the list of one database, cut to its share of the response limit.
type List[T any] struct {
	Items     []T
	Truncated bool // whether items were left out
}

// fit keeps the first items whose costs fit in bytes. It runs in the goroutine of the database, and copies
// what it keeps, so that the rest is freed before the other databases end.
func fit[T any](items []T, bytes int, cost func(T) int) List[T] {
	for i, item := range items {
		if bytes -= cost(item); bytes < 0 {
			return List[T]{Items: slices.Clone(items[:i]), Truncated: true}
		}
	}
	return List[T]{Items: items}
}

var catalogSession = SessionOptions{ReadOnly: true, Timeout: readTimeout}

// The cost arguments measure an item in the response, as Cost does.

// Schemas lists the schemas of each database.
func (c *Catalog) Schemas(ctx context.Context, databases []string, cost func(catalog.Schema) int) ([]Outcome[List[catalog.Schema]], error) {
	bytes := share(c.maxBytes, databases)
	return Across(ctx, c.pools, databases, catalogSession, func(ctx context.Context, s Session) (List[catalog.Schema], error) {
		schemas, err := c.reader.Schemas(ctx, s)
		return fit(schemas, bytes, cost), err
	})
}

// Objects lists the objects of one type in a schema of each database.
func (c *Catalog) Objects(ctx context.Context, databases []string, schema string, t catalog.ObjectType,
	cost func(catalog.Object) int,
) ([]Outcome[List[catalog.Object]], error) {
	bytes := share(c.maxBytes, databases)
	return Across(ctx, c.pools, databases, catalogSession, func(ctx context.Context, s Session) (List[catalog.Object], error) {
		objects, err := c.reader.Objects(ctx, s, schema, t)
		return fit(objects, bytes, cost), err
	})
}

// Details describes one object in each database; a database without it answers OBJECT_NOT_FOUND, and
// one whose details do not fit in its share RESULT_TOO_LARGE.
func (c *Catalog) Details(ctx context.Context, databases []string, schema, name string, t catalog.ObjectType,
	cost func(catalog.Details) int,
) ([]Outcome[catalog.Details], error) {
	bytes := share(c.maxBytes, databases)
	return Across(ctx, c.pools, databases, catalogSession, func(ctx context.Context, s Session) (catalog.Details, error) {
		d, err := c.reader.Details(ctx, s, schema, name, t)
		switch {
		case err != nil:
			return catalog.Details{}, err
		case d == nil:
			return catalog.Details{}, ErrObjectNotFound()
		case cost(*d) > bytes:
			return catalog.Details{}, ErrResultTooLarge()
		}
		return *d, nil
	})
}
