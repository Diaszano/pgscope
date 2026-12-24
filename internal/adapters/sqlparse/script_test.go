package sqlparse_test

import (
	"reflect"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

func TestCheckScript(t *testing.T) {
	for sql, want := range map[string]error{
		"SELECT 1":                                        nil,
		"":                                                nil,
		"VACUUM; UPDATE t SET a = 1; SELECT 2":            nil,
		"BEGIN; INSERT INTO t VALUES (1)":                 nil,
		"COPY t FROM '/tmp/x'":                            nil,
		"COPY t TO '/tmp/x'":                              nil,
		"COPY t TO PROGRAM 'cat'":                         nil,
		"SELECT hypopg_create_index('not sql')":           nil, // Inspect refuses it; the server decides here
		"COPY t FROM STDIN":                               access.NotAllowed(),
		"copy t to stdout":                                access.NotAllowed(),
		"COPY (SELECT 1) TO STDOUT":                       access.NotAllowed(),
		"SELECT 1; COPY t FROM STDIN; SELECT 2":           access.NotAllowed(),
		"SELECT 'a'; COPY t FROM STDIN":                   access.NotAllowed(),
		"SELECT 'a\\''; COPY t FROM STDIN; --'":           nil, // one string: the connection keeps standard_conforming_strings on
		"SELECT 1\x00; COPY t FROM STDIN":                 access.NotAllowed(),
		"SELECT FROM WHERE":                               access.NotAllowed(),
		"COPY t FROM STDIN;\n1\n\\.\n":                    access.NotAllowed(),
		"DO $$BEGIN COPY t FROM STDIN; END$$":             nil, // PL/pgSQL refuses COPY with the client
		"EXPLAIN SELECT 1; COPY t TO STDOUT (FORMAT csv)": access.NotAllowed(),
	} {
		if got := sqlparse.CheckScript(sql); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", sql, got, want)
		}
	}
}

func TestGuardrailsAcceptOnlyOneReadOnlySelect(t *testing.T) {
	for sql, ok := range map[string]bool{
		"SELECT 1":                               true,
		"SELECT * FROM t WHERE a > 1 ORDER BY a": true,
		"WITH x AS (SELECT 1) SELECT * FROM x":   true,
		"SELECT 1 UNION SELECT 2":                true,
		"VALUES (1)":                             true,
		"DELETE FROM private":                    false,
		"SHOW work_mem":                          false,
		"EXPLAIN SELECT 1":                       false,
		"SELECT 1; SELECT 2":                     false,
		"SELECT 1; COMMIT":                       false,
		"SELECT 1 INTO private":                  false,
		"CREATE TABLE x AS SELECT 1":             false,
		"WITH removed AS (DELETE FROM private RETURNING *) SELECT * FROM removed":                     false,
		"WITH x AS (SELECT 1), y AS (UPDATE t SET a = 1 RETURNING a) SELECT * FROM x":                 false,
		"WITH x AS (INSERT INTO t VALUES (1) RETURNING a) SELECT * FROM x":                            false,
		"WITH x AS (MERGE INTO t USING s ON t.a = s.a WHEN MATCHED THEN DELETE RETURNING *) SELECT 1": false,
		"SELECT * FROM private FOR UPDATE":                                                            false,
		"SELECT * FROM private FOR KEY SHARE":                                                         false,
		"SELECT * FROM (SELECT * FROM t FOR SHARE) x":                                                 false,
		"invalid SQL": false,
	} {
		facts, err := sqlparse.Inspect(sql)
		if err == nil {
			err = access.CheckSingleSelect(facts)
		}
		if (err == nil) != ok {
			t.Errorf("%q: error = %v", sql, err)
		}
	}
}
