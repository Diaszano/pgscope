package app

import (
	"context"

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
	pools  *Pools
	reader CatalogReader
}

// NewCatalog returns a Catalog that borrows sessions from p.
func NewCatalog(p *Pools, r CatalogReader) *Catalog { return &Catalog{pools: p, reader: r} }

var catalogSession = SessionOptions{ReadOnly: true, Timeout: readTimeout}

// Schemas lists the schemas of each database.
func (c *Catalog) Schemas(ctx context.Context, databases []string) ([]Outcome[[]catalog.Schema], error) {
	return Across(ctx, c.pools, databases, catalogSession, c.reader.Schemas)
}

// Objects lists the objects of one type in a schema of each database.
func (c *Catalog) Objects(ctx context.Context, databases []string, schema string, t catalog.ObjectType) ([]Outcome[[]catalog.Object], error) {
	return Across(ctx, c.pools, databases, catalogSession, func(ctx context.Context, s Session) ([]catalog.Object, error) {
		return c.reader.Objects(ctx, s, schema, t)
	})
}

// Details describes one object in each database; a database without it answers OBJECT_NOT_FOUND.
func (c *Catalog) Details(ctx context.Context, databases []string, schema, name string, t catalog.ObjectType) ([]Outcome[catalog.Details], error) {
	return Across(ctx, c.pools, databases, catalogSession, func(ctx context.Context, s Session) (catalog.Details, error) {
		d, err := c.reader.Details(ctx, s, schema, name, t)
		if err != nil {
			return catalog.Details{}, err
		}
		if d == nil {
			return catalog.Details{}, ErrObjectNotFound()
		}
		return *d, nil
	})
}
