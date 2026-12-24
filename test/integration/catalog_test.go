//go:build integration

package integration

import (
	"cmp"
	"reflect"
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
)

const weird = `We "ird" ação/%`

const catalogSetup = `
CREATE SCHEMA pgapp;
CREATE SCHEMA "We ""ird"" ação/%";
CREATE TABLE victim (id int);
CREATE TABLE parent (id int PRIMARY KEY);
CREATE TABLE t (a int NOT NULL, b int, c int, d int DEFAULT 7, e int,
  CONSTRAINT t_pk PRIMARY KEY (c, a),
  CONSTRAINT t_uq UNIQUE (b),
  CONSTRAINT t_ck CHECK (d > 0),
  CONSTRAINT t_ex EXCLUDE USING btree (e WITH =),
  CONSTRAINT t_fk FOREIGN KEY (d) REFERENCES parent (id));
CREATE TABLE u (x int, CONSTRAINT same CHECK (x > 0));
CREATE TABLE v (y int, CONSTRAINT same CHECK (y > 0));
CREATE VIEW vw AS SELECT a FROM t;
CREATE MATERIALIZED VIEW mv AS SELECT a FROM t;
CREATE INDEX mv_a ON mv (a);
CREATE INDEX t_b_late ON t (b);
CREATE INDEX t_b_early ON t (b);
CREATE SEQUENCE seq AS integer START 5 INCREMENT 3;
CREATE TABLE "We ""ird"" ação/%"."We ""ird"" ação/%" (id int);
GRANT USAGE ON SCHEMA pgapp, "We ""ird"" ação/%" TO ` + mcpRole + `;
GRANT SELECT ON victim, parent, t, u, v, vw, mv, seq, "We ""ird"" ação/%"."We ""ird"" ação/%" TO ` + mcpRole + `;`

// catalogOf serves a database where the role has only SELECT.
func catalogOf(t *testing.T) *app.Catalog {
	t.Helper()
	s := startPostgres(t)
	return app.NewCatalog(newPools(t, s, newDatabase(t, s, catalogSetup)), postgres.Catalog{})
}

// only returns the data of the single outcome of a call on the default database.
func only[T any](t *testing.T, got []app.Outcome[T], err error) T {
	t.Helper()
	if err != nil || len(got) != 1 || got[0].Err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	return got[0].Data
}

func TestCatalogSchemas(t *testing.T) {
	c := catalogOf(t)
	got, err := c.Schemas(t.Context(), nil)
	schemas := only(t, got, err)
	byName := map[string]string{}
	for _, s := range schemas {
		byName[s.Name] = s.Type
		if s.Owner == "" {
			t.Errorf("%s has no owner", s.Name)
		}
	}
	want := map[string]string{"public": "User Schema", "pgapp": "User Schema", weird: "User Schema", "pg_catalog": "System Schema", "information_schema": "System Information Schema"}
	for name, typ := range want {
		if byName[name] != typ {
			t.Errorf("%s is %q, want %q", name, byName[name], typ)
		}
	}
	sorted := slices.IsSortedFunc(schemas, func(a, b catalog.Schema) int { return cmp.Compare(a.Type, b.Type) })
	if !sorted {
		t.Errorf("not ordered by type: %+v", schemas)
	}
}

func TestCatalogObjects(t *testing.T) {
	c := catalogOf(t)
	list := func(schema string, typ catalog.ObjectType) []catalog.Object {
		return objects(t, c, schema, typ)
	}
	tables := list("public", catalog.TypeTable)
	var names []string
	for _, o := range tables {
		names = append(names, o.Name)
		if o.Schema != "public" || o.Type != "BASE TABLE" {
			t.Errorf("got %+v", o)
		}
	}
	if want := []string{"parent", "t", "u", "v", "victim"}; !slices.Equal(names, want) {
		t.Errorf("tables %v, want %v", names, want)
	}
	if got, want := list("public", catalog.TypeView), []catalog.Object{{Schema: "public", Name: "vw", Type: "VIEW"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("views %+v", got)
	}
	if got, want := list("public", catalog.TypeSequence), []catalog.Object{{Schema: "public", Name: "seq", DataType: "integer"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("sequences %+v", got)
	}
	var plpgsql *catalog.Object
	for _, o := range list("public", catalog.TypeExtension) {
		if o.Name == "plpgsql" {
			plpgsql = &o
		}
	}
	if plpgsql == nil || plpgsql.Version != "1.0" || plpgsql.Relocatable == nil || *plpgsql.Relocatable {
		t.Errorf("plpgsql %+v", plpgsql)
	}
	if got, want := list(weird, catalog.TypeTable), []catalog.Object{{Schema: weird, Name: weird, Type: "BASE TABLE"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("weird %+v", got)
	}
	for _, typ := range []catalog.ObjectType{catalog.TypeTable, catalog.TypeView, catalog.TypeSequence} {
		if got := list("missing", typ); got == nil || len(got) != 0 {
			t.Errorf("%s in a missing schema: %#v", typ, got)
		}
	}
}

func objects(t *testing.T, c *app.Catalog, schema string, typ catalog.ObjectType) []catalog.Object {
	t.Helper()
	got, err := c.Objects(t.Context(), nil, schema, typ)
	return only(t, got, err)
}

func TestCatalogSchemaNameIsAParameter(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, catalogSetup)
	c := app.NewCatalog(newPools(t, s, db), postgres.Catalog{})
	got := objects(t, c, "'; DROP TABLE victim; --", catalog.TypeTable)
	if got == nil || len(got) != 0 {
		t.Errorf("got %#v", got)
	}
	var n int
	if err := adminConn(t, s, db).QueryRow(t.Context(), "SELECT count(*) FROM pg_tables WHERE tablename = 'victim'").Scan(&n); err != nil || n != 1 {
		t.Errorf("victim count %d, %v", n, err)
	}
}

func details(t *testing.T, c *app.Catalog, schema, name string, typ catalog.ObjectType) catalog.Details {
	t.Helper()
	got, err := c.Details(t.Context(), nil, schema, name, typ)
	return only(t, got, err)
}

func TestCatalogTableDetails(t *testing.T) {
	c := catalogOf(t)
	d := details(t, c, "public", "t", catalog.TypeTable)
	if d.Schema != "public" || d.Name != "t" || d.Type != catalog.TypeTable || d.Relation == nil {
		t.Fatalf("got %+v", d)
	}
	seven := "7"
	wantColumns := []catalog.Column{
		{Name: "a", DataType: "integer", IsNullable: "NO"},
		{Name: "b", DataType: "integer", IsNullable: "YES"},
		{Name: "c", DataType: "integer", IsNullable: "NO"},
		{Name: "d", DataType: "integer", IsNullable: "YES", Default: &seven},
		{Name: "e", DataType: "integer", IsNullable: "YES"},
	}
	if !reflect.DeepEqual(d.Relation.Columns, wantColumns) {
		t.Errorf("columns %+v", d.Relation.Columns)
	}
	wantConstraints := []catalog.Constraint{
		{Name: "t_ck", Type: "CHECK", Columns: []string{"d"}},
		{Name: "t_ex", Type: "EXCLUDE", Columns: []string{"e"}},
		{Name: "t_fk", Type: "FOREIGN KEY", Columns: []string{"d"}},
		{Name: "t_pk", Type: "PRIMARY KEY", Columns: []string{"c", "a"}},
		{Name: "t_uq", Type: "UNIQUE", Columns: []string{"b"}},
	}
	if !reflect.DeepEqual(d.Relation.Constraints, wantConstraints) {
		t.Errorf("constraints %+v", d.Relation.Constraints)
	}
	var indexes []string
	for _, i := range d.Relation.Indexes {
		indexes = append(indexes, i.Name)
	}
	if want := []string{"t_b_early", "t_b_late", "t_ex", "t_pk", "t_uq"}; !slices.Equal(indexes, want) {
		t.Errorf("indexes %v", indexes)
	}
}

func TestCatalogConstraintsOfTwoTablesDoNotMix(t *testing.T) {
	c := catalogOf(t)
	for name, column := range map[string]string{"u": "x", "v": "y"} {
		want := []catalog.Constraint{{Name: "same", Type: "CHECK", Columns: []string{column}}}
		if got := details(t, c, "public", name, catalog.TypeTable).Relation.Constraints; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestCatalogViewsAndWeirdNames(t *testing.T) {
	c := catalogOf(t)
	if d := details(t, c, "public", "vw", catalog.TypeView); len(d.Relation.Columns) != 1 || d.Relation.Constraints == nil || d.Relation.Indexes == nil {
		t.Errorf("view %+v", d.Relation)
	}
	mv := details(t, c, "public", "mv", catalog.TypeView)
	if len(mv.Relation.Columns) != 0 || len(mv.Relation.Indexes) != 1 || mv.Relation.Indexes[0].Name != "mv_a" {
		t.Errorf("materialized view %+v", mv.Relation)
	}
	if d := details(t, c, weird, weird, catalog.TypeTable); d.Name != weird || len(d.Relation.Columns) != 1 {
		t.Errorf("weird %+v", d)
	}
}

func TestCatalogSequenceAndExtensionDetails(t *testing.T) {
	c := catalogOf(t)
	if got, want := details(t, c, "public", "seq", catalog.TypeSequence).Sequence, (&catalog.Sequence{DataType: "integer", StartValue: "5", Increment: "3"}); !reflect.DeepEqual(got, want) {
		t.Errorf("sequence %+v", got)
	}
	e := details(t, c, "public", "plpgsql", catalog.TypeExtension).Extension
	if e == nil || e.Name != "plpgsql" || e.Version != "1.0" || e.Relocatable == nil || *e.Relocatable {
		t.Errorf("extension %+v", e)
	}
}

func TestCatalogMissingObject(t *testing.T) {
	c := catalogOf(t)
	for _, typ := range []catalog.ObjectType{catalog.TypeTable, catalog.TypeView, catalog.TypeSequence, catalog.TypeExtension} {
		got, err := c.Details(t.Context(), nil, "public", "nope", typ)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %+v, %v", typ, got, err)
		}
		wantCode(t, got[0].Err, "OBJECT_NOT_FOUND")
	}
}
