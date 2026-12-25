package sqlparse_test

import (
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

func TestHypotheticalIndex(t *testing.T) {
	for _, c := range []struct {
		table   string
		columns []string
		using   string
		want    string
	}{
		{"title_basics", []string{"LOWER(primary_title)"}, "", "CREATE INDEX ON title_basics USING btree (lower(primary_title))"},
		{"public.t", []string{"start_year DESC", "b"}, "btree", "CREATE INDEX ON public.t USING btree (start_year DESC, b)"},
		{`"T"`, []string{"a"}, "hash", `CREATE INDEX ON "T" USING hash (a)`},
		{"t", []string{`"x); DROP TABLE t; --"`}, "", `CREATE INDEX ON t USING btree ("x); DROP TABLE t; --")`}, // only a name
		// Names are quoted only when they need it, the way the server would show them.
		{
			`"public"."orders"`,
			[]string{`"customer_id"`, `"userId"`, `"select"`, `"UPPER"`, `"a b"`, `"user"`},
			"",
			`CREATE INDEX ON public.orders USING btree (customer_id, "userId", "select", "UPPER", "a b", "user")`,
		},
	} {
		definition, facts, err := sqlparse.Binder{}.HypotheticalIndex(c.table, c.columns, c.using)
		if err != nil || definition != c.want || !slices.Equal(facts.Statements, []string{"SelectStmt"}) {
			t.Errorf("HypotheticalIndex(%s, %v, %s) = %q, %v, %v", c.table, c.columns, c.using, definition, facts.Statements, err)
		}
	}
}

func TestHypotheticalIndexFactsSeeTheIndexText(t *testing.T) {
	_, facts, err := sqlparse.Binder{}.HypotheticalIndex("t", []string{"lower(a)"}, "")
	if err != nil || !slices.ContainsFunc(facts.Functions, func(f []string) bool { return slices.Equal(f, []string{"lower"}) }) {
		t.Errorf("functions %v, %v", facts.Functions, err)
	}
	_, facts, err = sqlparse.Binder{}.HypotheticalIndex("t", []string{"public.f(a)"}, "")
	if err != nil || access.CheckRestricted(facts) == nil {
		t.Errorf("a function of public in the index was accepted: %v", err)
	}
}

func TestHypotheticalIndexRefusesAnythingButOneIndex(t *testing.T) {
	for _, c := range []struct {
		table   string
		columns []string
		using   string
	}{
		{"t", nil, ""},
		{"t", []string{}, "btree"},
		{"t", []string{"x); DROP TABLE t; --"}, ""},
		{"t", []string{"a"}, "btree (a); CREATE INDEX ON t USING btree"},
		{"t (a); CREATE INDEX ON u", []string{"b"}, ""},
		{"t", []string{"a) WHERE (1 = 1); DROP TABLE t; SELECT (1"}, ""},
		{"t", []string{"a\x00"}, ""},
		{"", []string{"a"}, ""},
		{"t", []string{"a'); DROP TABLE t; --"}, ""},
	} {
		_, _, err := sqlparse.Binder{}.HypotheticalIndex(c.table, c.columns, c.using)
		wantCode(t, err, "INVALID_ARGUMENT", "Each hypothetical index must be a single CREATE INDEX definition.")
	}
}
