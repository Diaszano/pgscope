package sqlparse_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
)

func TestDestructive(t *testing.T) {
	for _, c := range []struct {
		sql     string
		reasons []string
	}{
		{"DROP TABLE orders", []string{"DROP TABLE"}},
		{"DROP TABLE IF EXISTS orders CASCADE", []string{"DROP TABLE"}},
		{"DROP INDEX idx", []string{"DROP INDEX"}},
		{"DROP SCHEMA app", []string{"DROP SCHEMA"}},
		{"DROP FUNCTION f(int)", []string{"DROP FUNCTION"}},
		{"DROP MATERIALIZED VIEW mv", []string{"DROP MATVIEW"}},
		{"DROP FOREIGN TABLE ft", []string{"DROP FOREIGN TABLE"}},
		{"DROP DATABASE app", []string{"DROP DATABASE"}},
		{"DROP ROLE bob", []string{"DROP ROLE"}},
		{"DROP OWNED BY bob", []string{"DROP OWNED"}},
		{"DROP TABLESPACE ts", []string{"DROP TABLESPACE"}},
		{"DROP SUBSCRIPTION s", []string{"DROP SUBSCRIPTION"}},
		{"DROP USER MAPPING FOR bob SERVER s", []string{"DROP USER MAPPING"}},
		{"TRUNCATE orders", []string{"TRUNCATE"}},
		{"DELETE FROM orders", []string{"DELETE without WHERE"}},
		{"DELETE FROM orders USING customers", []string{"DELETE without WHERE"}},
		{"UPDATE orders SET total = 0", []string{"UPDATE without WHERE"}},
		{"ALTER TABLE orders DROP COLUMN total", []string{"ALTER TABLE DROP COLUMN"}},
		{"WITH gone AS (DELETE FROM orders RETURNING *) SELECT * FROM gone", []string{"DELETE without WHERE"}},
		{"EXPLAIN ANALYZE DELETE FROM orders", []string{"DELETE without WHERE"}},
		{"EXPLAIN (ANALYZE, BUFFERS) UPDATE orders SET total = 0", []string{"UPDATE without WHERE"}},
		{"COPY (DELETE FROM orders RETURNING *) TO STDOUT", []string{"DELETE without WHERE"}},
		{"SELECT 1; DROP TABLE orders", []string{"DROP TABLE"}},
		{"BEGIN; DELETE FROM orders; ROLLBACK", []string{"DELETE without WHERE"}},
		{"TRUNCATE a; DROP TABLE b; TRUNCATE c", []string{"TRUNCATE", "DROP TABLE"}},
		// Preparing or installing a rule is one step away from running it in the same call.
		{"PREPARE wipe AS DELETE FROM orders; EXECUTE wipe", []string{"DELETE without WHERE"}},
		{"CREATE RULE r AS ON INSERT TO orders DO INSTEAD DELETE FROM orders", []string{"DELETE without WHERE"}},
		{"SELECT 1 /* " + strings.Repeat("x", 5000) + " */; DROP TABLE orders", []string{"DROP TABLE"}},
	} {
		if got := sqlparse.Destructive(c.sql); !slices.Equal(got, c.reasons) {
			t.Errorf("%.80q: got %q, want %q", c.sql, got, c.reasons)
		}
	}
}

func TestDestructiveIgnoresWhatDoesNotRunOrParse(t *testing.T) {
	for _, sql := range []string{
		"SELECT * FROM orders",
		"INSERT INTO orders VALUES (1)",
		"DELETE FROM orders WHERE id = 1",
		"UPDATE orders SET total = 0 WHERE id = 1",
		"CREATE TABLE t (id int)",
		"ALTER TABLE orders ADD COLUMN note text",
		"ALTER TABLE orders DROP CONSTRAINT orders_pkey",
		// Nothing below executes the statement it contains.
		"EXPLAIN DELETE FROM orders",
		"CREATE FUNCTION wipe() RETURNS void LANGUAGE sql BEGIN ATOMIC DELETE FROM orders; END",
		// Declared limits of the detector.
		"DELETE FROM orders WHERE true",
		"DO $$ BEGIN DELETE FROM orders; END $$",
		"MERGE INTO orders o USING src s ON o.id = s.id WHEN MATCHED THEN DELETE",
		// Text that does not parse is left to the database, which pgscope refuses before it runs.
		"DROP TABEL orders",
		"\\d orders",
		"",
		"-- just a comment",
		"SELECT '\xff'",
	} {
		if got := sqlparse.Destructive(sql); len(got) != 0 {
			t.Errorf("%q: got %q", sql, got)
		}
	}
}
