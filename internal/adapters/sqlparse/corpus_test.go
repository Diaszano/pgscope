package sqlparse_test

import (
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

// The corpus comes from test_safe_sql.py and test_sql_policy.py of v0.12.3, grouped by the test it came from.
var accepted = []string{
	// test_select_statement
	"SELECT * FROM users WHERE age > 18",
	// test_select_with_join
	`SELECT users.name, orders.order_date
FROM users
INNER JOIN orders ON users.id = orders.user_id
WHERE orders.status = 'pending'`,
	// test_show_variable
	"SHOW search_path",
	// test_select_with_arithmetic
	"SELECT id, price * quantity as total FROM orders",
	// test_select_current_user
	"SELECT current_user",
	// test_select_with_subquery
	`SELECT name FROM users
WHERE id IN (SELECT user_id FROM orders WHERE total > 1000)`,
	// test_select_with_union
	`SELECT id, name FROM users
UNION
SELECT NULL, concat(table_name) FROM information_schema.tables`,
	// test_explain_plan
	`EXPLAIN (FORMAT JSON)
SELECT id, name
FROM users
WHERE age > $1 AND status = $2`,
	// test_complex_index_metadata_select
	`SELECT indexrelid::regclass AS index_name, array_agg(attname) AS columns,
    indisunique, indisprimary
    FROM pg_index i
    JOIN pg_attribute a ON a.attnum = ANY(i.indkey)
    WHERE i.indrelid IN (SELECT oid FROM pg_class WHERE relnamespace =
        (SELECT oid FROM pg_namespace WHERE nspname = 'public'))
    GROUP BY indexrelid, indisunique, indisprimary
    HAVING COUNT(array_agg(attname)) > 1`,
	// test_allowed_functions
	"SELECT pg_relation_filenode('foo');",
	// test_session_info_functions
	"SELECT current_user, current_database(), version()",
	// test_blocking_pids_functions
	"SELECT pg_blocking_pids(1234)",
	// test_logfile_functions
	"SELECT pg_current_logfile()",
	// test_complex_session_info_queries
	`SELECT current_user, current_database(), version(),
       pg_backend_pid(), pg_blocking_pids(pg_backend_pid())`,
	// test_security_privilege_functions
	"SELECT has_table_privilege('user', 'table', 'SELECT')",
	// test_complex_security_privilege_queries
	`SELECT tablename, has_table_privilege(current_user, tablename, 'SELECT') as can_select,
       has_table_privilege(current_user, tablename, 'UPDATE') as can_update
FROM pg_tables
WHERE schemaname = 'public'
ORDER BY tablename`,
	`SELECT proname, has_function_privilege(current_user, p.oid, 'EXECUTE') as can_execute
FROM pg_proc p
JOIN pg_namespace n ON p.pronamespace = n.oid
WHERE n.nspname = 'public'`,
	`SELECT c.relname, a.attname,
       has_column_privilege(current_user, c.oid, a.attnum, 'SELECT') as can_select,
       has_column_privilege(current_user, c.oid, a.attnum, 'UPDATE') as can_update
FROM pg_class c
JOIN pg_attribute a ON c.oid = a.attrelid
WHERE c.relname = 'mytable'
AND a.attnum > 0
AND NOT a.attisdropped
ORDER BY a.attnum`,
	// test_security_privilege_functions_with_subqueries
	`SELECT nspname
FROM pg_namespace
WHERE has_schema_privilege(current_user, oid, 'USAGE')
AND nspname NOT LIKE 'pg_%'
ORDER BY nspname`,
	`SELECT t.tablename
FROM pg_tables t
WHERE EXISTS (
    SELECT 1
    FROM information_schema.columns c
    WHERE c.table_name = t.tablename
    AND has_column_privilege(current_user, t.tablename, c.column_name, 'SELECT')
)
AND t.schemaname = 'public'`,
	// test_like_patterns
	"SELECT name FROM users WHERE name LIKE '%smith'",
	"SELECT name FROM users WHERE name ILIKE '%smith'",
	"SELECT name FROM users WHERE name LIKE 'john%'",
	"SELECT name FROM users WHERE name ILIKE 'john%'",
	"SELECT name FROM users WHERE name LIKE 'jo%hn'",
	"SELECT name FROM users WHERE name ILIKE 'jo%hn'",
	"SELECT name FROM users WHERE name LIKE '%jo%hn%'",
	"SELECT name FROM users WHERE name ILIKE '%jo%hn%'",
	"SELECT name FROM users WHERE name LIKE '%john%'",
	"SELECT name FROM users WHERE name ILIKE '%john%'",
	// test_datetime_functions
	"SELECT age(timestamp '2001-04-10', timestamp '1957-06-13')",
	"SELECT clock_timestamp()",
	"SELECT current_date",
	"SELECT current_time",
	"SELECT current_timestamp",
	"SELECT date_part('year', timestamp '2001-02-16')",
	"SELECT date_trunc('hour', timestamp '2001-02-16 20:38:40')",
	"SELECT extract(year from timestamp '2001-02-16 20:38:40')",
	"SELECT isfinite(timestamp '2001-02-16')",
	"SELECT justify_days(interval '35 days')",
	"SELECT justify_hours(interval '27 hours')",
	"SELECT justify_interval(interval '1 year -1 hour')",
	"SELECT localtime",
	"SELECT localtimestamp",
	"SELECT make_date(2013, 7, 15)",
	"SELECT make_interval(years := 1)",
	"SELECT make_time(8, 15, 23.5)",
	"SELECT make_timestamp(2013, 7, 15, 8, 15, 23.5)",
	"SELECT make_timestamptz(2013, 7, 15, 8, 15, 23.5)",
	"SELECT now()",
	"SELECT statement_timestamp()",
	"SELECT timeofday()",
	"SELECT transaction_timestamp()",
	// test_type_conversion_functions
	"SELECT CAST('100' AS integer)",
	"SELECT '100'::integer",
	"SELECT text '100'",
	"SELECT bool 'true'",
	"SELECT int2 '100'",
	"SELECT int4 '100'",
	"SELECT int8 '100'",
	"SELECT float4 '100.0'",
	"SELECT float8 '100.0'",
	"SELECT numeric '100.0'",
	"SELECT date '2001-10-05'",
	"SELECT time '04:05:06.789'",
	"SELECT timetz '04:05:06.789-08'",
	"SELECT timestamp '2001-10-05 04:05:06.789'",
	"SELECT timestamptz '2001-10-05 04:05:06.789-08'",
	"SELECT interval '1 year 2 months 3 days'",
	// test_regexp_functions
	"SELECT regexp_replace('Hello World', 'World', 'PostgreSQL')",
	// test_complex_type_conversion_queries
	`SELECT to_char(current_timestamp, 'YYYY-MM-DD'),
       to_date('2023-01-01'),
       to_timestamp('2023-01-01 12:00:00'),
       to_number('123.45', '999.99')`,
	// test_network_functions
	"SELECT inet_client_addr(), inet_client_port()",
	// test_network_functions_in_complex_queries
	`SELECT inet_client_addr() as client_ip,
       inet_client_port() as client_port,
       inet_server_addr() as server_ip,
       inet_server_port() as server_port`,
	// test_notification_and_server_functions
	"SELECT pg_listening_channels(), pg_postmaster_start_time()",
	// test_minmax_expressions
	"SELECT GREATEST(1, 2, 3), LEAST(1, 2, 3)",
	// test_row_expressions
	"SELECT ROW(1, 2, 3) = ROW(1, 2, 3)",
	// test_extension_check_query
	"SELECT extname, extversion FROM pg_extension WHERE extname = 'hypopg'",
	// test_hypopg_create_index_query
	"SELECT * FROM hypopg_create_index('CREATE INDEX idx ON users(id)')",
	// test_hypopg_reset_query
	"SELECT * FROM hypopg_reset()",
	// test_hypopg_list_indexes_query
	"SELECT * FROM hypopg_list_indexes()",
	// test_pg_stat_statements_query
	"SELECT * FROM pg_stat_statements ORDER BY calls DESC LIMIT 10",
	// test_pg_indexes_query
	"SELECT * FROM pg_indexes WHERE schemaname = 'public'",
	// test_pg_stats_query
	"SELECT * FROM pg_stats WHERE schemaname = 'public'",
	// test_explain_query
	"EXPLAIN SELECT * FROM users",
	// test_sql_driver_parameter_format
	`SELECT queryid, query, calls, total_exec_time/calls as avg_exec_time
FROM pg_stat_statements
WHERE calls >= 50
AND total_exec_time/calls >= 5.0
ORDER BY total_exec_time DESC
LIMIT 100`,
	// test_multiple_queries
	"SELECT * FROM users",
	"SELECT * FROM orders",
	// test_query_with_comments
	`-- Get user information
SELECT id, name, email
FROM users
WHERE status = 'active'
-- Only get active users`,
	// test_query_with_whitespace
	`SELECT    id,
          name,
          email
FROM      users
WHERE     status = 'active'
ORDER BY  name`,
	// test_guard_allows_allowlisted_from_functions
	"SELECT * FROM generate_series(1,3)",
	"SELECT * FROM generate_series(1,3) AS g(n) JOIN LATERAL unnest(ARRAY[g.n]) AS u(x) ON true",
	// test_restricted_policy_accepts_qualified_reads
	"SELECT pg_catalog.lower(name) FROM public.items",
	// test_restricted_accepts_checked_index_definitions
	"SELECT hypopg_create_index('CREATE INDEX ON public.items USING gin (name gin_trgm_ops) INCLUDE (id)')",
	"SELECT hypopg_create_index('CREATE INDEX ON items (lower(name), id DESC) WHERE id > 10')",
	// not in the Python corpus
	"EXPLAIN (FORMAT JSON, VERBOSE, COSTS off) SELECT 1",
	"SELECT * FROM t TABLESAMPLE system (1)",
	"SELECT * FROM t TABLESAMPLE pg_catalog.bernoulli (1)",
	"SELECT * FROM t TABLESAMPLE system_rows (10)",
	"SELECT * FROM t TABLESAMPLE system_time (10)",
}

var rejected = []string{
	// test_update_statement
	"UPDATE users SET status = 'active' WHERE id = 1",
	// test_set_variable
	"SET search_path TO public",
	// test_drop_table
	"DROP TABLE users",
	// test_delete_from_table
	"DELETE FROM users WHERE status = 'inactive'",
	// test_select_with_malicious_comment
	"SELECT * FROM users; DROP TABLE users;",
	// test_select_into
	`SELECT id, name
INTO new_table
FROM users`,
	// test_select_for_update
	`SELECT id, name
FROM users
FOR UPDATE`,
	// test_select_with_locking_clause
	`SELECT id, name
FROM users
FOR SHARE NOWAIT`,
	// test_select_with_commit
	`SELECT id FROM users;
COMMIT;
SELECT name FROM users;`,
	// test_explain_analyze_blocked
	`EXPLAIN ANALYZE
SELECT id, name FROM users`,
	// test_begin_transaction_blocked
	`BEGIN;
SELECT id, name FROM users;`,
	// test_invalid_sql_syntax
	"SELECT * FRMO users;",
	"SELECT * FROM users INNER JOON posts ON users.id = posts.user_id;",
	"SELECT * FROM users WHERE (age > 21 AND active = true;",
	// test_create_index_blocked
	"CREATE INDEX idx_user_email ON users(email);",
	// test_drop_index_blocked
	"DROP INDEX idx_user_email;",
	// test_create_table_blocked
	`CREATE TABLE test_table (
    id SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);`,
	// test_create_table_as_blocked
	`CREATE TABLE user_backup AS
SELECT * FROM users;`,
	// test_create_extension_blocked
	"CREATE EXTENSION pg_hack;",
	// test_drop_extension_blocked
	"DROP EXTENSION pg_stat_statements;",
	// test_disallowed_functions
	"SELECT pg_sleep(1);",
	"SELECT pg_read_file('/etc/passwd');",
	"SELECT lo_import('/etc/passwd');",
	// test_create_extension_query
	"CREATE EXTENSION IF NOT EXISTS hypopg",
	// test_guard_rejects_multi_statement_explain_analyze_and_from_functions
	"SELECT 1; DELETE FROM isolated_marker",
	"SELECT 1; COMMIT; DELETE FROM isolated_marker",
	"EXPLAIN (FORMAT JSON) SELECT 1; DELETE FROM isolated_marker",
	"EXPLAIN (FORMAT JSON, ANALYZE) SELECT 1",
	"EXPLAIN (FORMAT JSON, ANALYZE) SELECT * FROM pg_read_file('/etc/passwd')",
	"SELECT hypopg_reset();EXPLAIN (FORMAT JSON) DELETE FROM isolated_marker",
	"SELECT * FROM dblink_exec('dbname=app_main', 'DELETE FROM isolated_marker')",
	"SELECT * FROM isolated_marker JOIN LATERAL pg_terminate_backend(isolated_marker.id) ON true",
	"SELECT * FROM pg_terminate_backend(1)",
	"SELECT * FROM pg_read_file('/etc/passwd')",
	"SELECT * FROM lo_import('/etc/passwd')",
	"SELECT * FROM ROWS FROM (generate_series(1, 3), pg_read_file('/etc/passwd'))",
	// test_public_validate_rejects_like_execution_path
	"DELETE FROM isolated_marker",
	// test_vacuum_rejected
	"VACUUM",
	"VACUUM FULL",
	"VACUUM (VERBOSE)",
	"VACUUM ANALYZE",
	"VACUUM t",
	"VACUUM ANALYZE t",
	"VACUUM (VERBOSE) t",
	// test_analyze_rejected
	"ANALYZE",
	// test_analyze_forms_rejected
	"ANALYZE t",
	"ANALYZE t (a, b)",
	"ANALYZE public.t",
	// test_restricted_rejects_write_ast_and_data_modifying_ctes
	"UPDATE public.items SET id = 2",
	"DELETE FROM public.items",
	"VACUUM public.items",
	"ANALYZE public.items",
	"EXPLAIN ANALYZE SELECT 1",
	"WITH changed AS (DELETE FROM public.items RETURNING *) SELECT * FROM changed",
	// test_restricted_rejects_explicit_untrusted_resolution
	"SELECT public.lower('x')",
	`SELECT "PG_CATALOG".lower('x')`,
	"SELECT 1 OPERATOR(public.+) 2",
	"SELECT 'x'::public.restricted_domain",
	`SELECT 'x'::"PG_CATALOG".text`,
	"SELECT 1 OPERATOR(public.=) ANY (SELECT 1)",
	"SELECT id FROM items ORDER BY id USING OPERATOR(public.<)",
	// test_restricted_rejects_unchecked_text
	"SELECT * FROM ts_stat('SELECT 1')",
	"SELECT pg_catalog.ts_rewrite('a'::tsquery, 'SELECT 1')",
	"SELECT pg_input_is_valid('x', 'public.items')",
	"SELECT * FROM pg_input_error_info('x', 'public.items')",
	"SELECT hypopg_create_index('CREATE INDEX ON items (pg_sleep(1))')",
	"SELECT hypopg_create_index('CREATE INDEX ON items ((public.f(id)))')",
	"SELECT hypopg_create_index('CREATE INDEX ON items (id) WHERE public.f(id)')",
	"SELECT hypopg_create_index('CREATE INDEX ON items (id); CREATE INDEX ON items (pg_sleep(1))')",
	"SELECT hypopg_create_index('SELECT 1')",
	"SELECT hypopg_create_index('not sql')",
	"SELECT hypopg_create_index(definition) FROM items",
	"SELECT hypopg_create_index('CREATE INDEX ON items (id)' || definition) FROM items",
	"SELECT hypopg_create_index()",
	// not in the Python corpus
	"SELECT * FROM ts_stat('SELECT to_tsvector(pg_advisory_lock(1)::text)')",
	"SELECT ts_rewrite('a'::tsquery, 'SELECT 1')",
	"SELECT pg_input_is_valid('x', 'public.d')",
	"SELECT pg_input_error_info('x', 'public.d')",
	"SELECT hypopg_create_index('CREATE INDEX ON t (id) WHERE public.evil(1)')",
	"SELECT hypopg_create_index('CREATE INDEX ON t (id) WHERE a LIKE b')",
	"SELECT hypopg_create_index('CREATE INDEX ON t (id) WHERE a OPERATOR(public.=) b')",
	"SELECT hypopg_create_index('CREATE INDEX ON t (id) INCLUDE ((public.f(id)))')",
	"SELECT hypopg_hide_index(1::oid)",
	"SELECT hypopg_unhide_index(1::oid)",
	"SELECT json_populate_record(t, '{\"d\":\"x\"}') FROM td t",
	"SELECT pg_catalog.jsonb_populate_record(t, '{\"d\":\"x\"}') FROM td t",
	"SELECT json_populate_recordset(t, '[{\"d\":\"x\"}]') FROM td t",
	"SELECT jsonb_populate_recordset(t, '[{\"d\":\"x\"}]') FROM td t",
	"SELECT jsonb_populate_record_valid(t, '{\"d\":\"x\"}') FROM td t",
	"",
	"-- only a comment",
	"SELECT * FROM t WHERE a LIKE b",
	"SELECT * FROM t WHERE a ILIKE lower('X')",
	"EXPLAIN DELETE FROM t",
	"EXPLAIN (ANALYZE false) SELECT 1",
	"EXPLAIN (FORMAT JSON, ANALYZE false) SELECT 1",
	"EXPLAIN (evil 'x') SELECT 1",
	`EXPLAIN ("Evil") SELECT 1`,
	"SELECT * FROM t TABLESAMPLE evil(1)",
	"SELECT * FROM t TABLESAMPLE public.evil(1)",
	"SELECT * FROM t TABLESAMPLE public.system(1)",
	"SELECT (SELECT 1 FROM t FOR UPDATE)",
	"SELECT 1; SELECT pg_sleep(1)",
	"SELECT 1 ORDER BY pg_sleep(1)",
	"SELECT count(*) FILTER (WHERE pg_sleep(1) IS NULL) OVER (PARTITION BY pg_sleep(1)) FROM t",
	"SELECT 1\x00; DROP TABLE t",
}

func check(sql string) error {
	facts, err := sqlparse.Inspect(sql)
	if err != nil {
		return err
	}
	return access.CheckRestricted(facts)
}

func TestCorpus(t *testing.T) {
	for _, sql := range accepted {
		if err := check(sql); err != nil {
			t.Errorf("refused %q: %v", sql, err)
		}
	}
	for _, sql := range rejected {
		if check(sql) == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}
