package postgres

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

// Health reads the health statistics of PostgreSQL with the SQL of the Python version. It implements
// app.HealthReader. Seconds and percentages are cast to float8 and counts to int8. Ages use clock_timestamp():
// every check runs in one transaction, whose now() is the time it began.
type Health struct {
	Recheck time.Duration // the wait before the second sample of a high replication lag; 0 means 1 s
}

const (
	allIndexesSQL = `SELECT schemaname::text AS schema, t.relname::text AS table, ix.relname::text AS name,
       regexp_replace(pg_get_indexdef(i.indexrelid), '^[^\(]*\((.*)\)$', '\1') AS columns,
       regexp_replace(pg_get_indexdef(i.indexrelid), '.* USING ([^ ]*) \(.*', '\1') AS using,
       indisunique AS unique, indisprimary AS primary, indisvalid AS valid, indexprs::text, indpred::text
FROM pg_index i
INNER JOIN pg_class t ON t.oid = i.indrelid
INNER JOIN pg_class ix ON ix.oid = i.indexrelid
LEFT JOIN pg_stat_user_indexes ui ON ui.indexrelid = i.indexrelid
WHERE schemaname IS NOT NULL
ORDER BY 1, 2`

	indexBloatSQL = `WITH btree_index_atts AS (
    SELECT nspname, relname, reltuples, relpages, indrelid, relam,
           regexp_split_to_table(indkey::text, ' ')::smallint AS attnum, indexrelid as index_oid
    FROM pg_index
    JOIN pg_class ON pg_class.oid = pg_index.indexrelid
    JOIN pg_namespace ON pg_namespace.oid = pg_class.relnamespace
    JOIN pg_am ON pg_class.relam = pg_am.oid
    WHERE pg_am.amname = 'btree'
),
index_item_sizes AS (
    SELECT i.nspname, i.relname, i.reltuples, i.relpages, i.relam,
           (quote_ident(s.schemaname) || '.' || quote_ident(s.tablename))::regclass AS starelid,
           a.attrelid AS table_oid, index_oid,
           current_setting('block_size')::numeric AS bs,
           CASE WHEN version() ~ 'mingw32' OR version() ~ '64-bit' THEN 8 ELSE 4 END AS maxalign,
           24 AS pagehdr,
           CASE WHEN max(coalesce(s.null_frac,0)) = 0 THEN 2 ELSE 6 END AS index_tuple_hdr,
           sum( (1-coalesce(s.null_frac, 0)) * coalesce(s.avg_width, 2048) ) AS nulldatawidth
    FROM pg_attribute AS a
    JOIN pg_stats AS s ON (quote_ident(s.schemaname) || '.' || quote_ident(s.tablename))::regclass=a.attrelid AND s.attname = a.attname
    JOIN btree_index_atts AS i ON i.indrelid = a.attrelid AND a.attnum = i.attnum
    WHERE a.attnum > 0
    GROUP BY 1, 2, 3, 4, 5, 6, 7, 8, 9
),
index_aligned AS (
    SELECT maxalign, bs, nspname, relname AS index_name, reltuples, relpages, relam, table_oid, index_oid,
           ( 2 +
               maxalign - CASE WHEN index_tuple_hdr%maxalign = 0 THEN maxalign ELSE index_tuple_hdr%maxalign END
           + nulldatawidth + maxalign - CASE
                   WHEN nulldatawidth::integer%maxalign = 0 THEN maxalign
                   ELSE nulldatawidth::integer%maxalign
               END
           )::numeric AS nulldatahdrwidth, pagehdr
    FROM index_item_sizes AS s1
),
otta_calc AS (
    SELECT bs, nspname, table_oid, index_oid, index_name, relpages,
           coalesce(
               ceil((reltuples*(4+nulldatahdrwidth))/(bs-pagehdr::float)) +
               CASE WHEN am.amname IN ('hash','btree') THEN 1 ELSE 0 END , 0
           ) AS otta
    FROM index_aligned AS s2
    LEFT JOIN pg_am am ON s2.relam = am.oid
),
raw_bloat AS (
    SELECT nspname, c.relname AS table_name, index_name,
           bs*(sub.relpages)::bigint AS totalbytes,
           CASE WHEN sub.relpages <= otta THEN 0 ELSE bs*(sub.relpages-otta)::bigint END AS wastedbytes,
           CASE WHEN sub.relpages <= otta THEN 0 ELSE bs*(sub.relpages-otta)::bigint * 100 / (bs*(sub.relpages)::bigint) END AS realbloat,
           pg_relation_size(sub.table_oid) as table_bytes,
           stat.idx_scan as index_scans,
           stat.indexrelid
    FROM otta_calc AS sub
    JOIN pg_class AS c ON c.oid=sub.table_oid
    JOIN pg_stat_user_indexes AS stat ON sub.index_oid = stat.indexrelid
)
SELECT table_name::text AS table, index_name::text AS index, wastedbytes::int8 AS bloat_bytes, totalbytes::int8 AS index_bytes
FROM raw_bloat rb
INNER JOIN pg_index i ON i.indexrelid = rb.indexrelid
WHERE wastedbytes >= $1
ORDER BY wastedbytes DESC, index_name`

	unusedIndexesSQL = `SELECT relname::text AS table, indexrelname::text AS index, pg_relation_size(i.indexrelid)::int8 AS size_bytes,
       idx_scan::int8 as index_scans, indisprimary AS primary
FROM pg_stat_user_indexes ui
INNER JOIN pg_index i ON ui.indexrelid = i.indexrelid
WHERE NOT indisunique AND idx_scan <= $1
ORDER BY pg_relation_size(i.indexrelid) DESC, relname ASC`

	connectionsSQL = `SELECT COUNT(*) FILTER (WHERE backend_type = 'client backend')::int8 AS total,
       COUNT(*) FILTER (WHERE backend_type = 'client backend' AND state = 'idle in transaction')::int8 AS idle,
       (current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int
         - COALESCE(current_setting('reserved_connections', true)::int, 0))::int8 AS capacity
FROM pg_stat_activity`

	wraparoundSQL = `SELECT n.nspname::text AS schema, c.relname::text AS table,
       $1::int8 - GREATEST(AGE(c.relfrozenxid), AGE(t.relfrozenxid)) AS transactions_left
FROM pg_class c
INNER JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_class t ON c.reltoastrelid = t.oid
WHERE c.relkind = 'r' AND ($1::int8 - GREATEST(AGE(c.relfrozenxid), AGE(t.relfrozenxid))) < $2::int8
ORDER BY 3, 1, 2`

	sequencesHealthSQL = `WITH associations AS (
    SELECT d.objid AS seq_oid, d.refobjid AS table_oid, d.refobjsubid AS attnum
    FROM pg_catalog.pg_depend d
    JOIN pg_catalog.pg_class sq ON sq.oid = d.objid AND sq.relkind = 'S'
    WHERE d.classid = 'pg_catalog.pg_class'::regclass
      AND d.refclassid = 'pg_catalog.pg_class'::regclass AND d.deptype IN ('a', 'i')
    UNION
    SELECT d.refobjid, ad.adrelid, ad.adnum
    FROM pg_catalog.pg_depend d
    JOIN pg_catalog.pg_attrdef ad ON ad.oid = d.objid
    JOIN pg_catalog.pg_class sq ON sq.oid = d.refobjid AND sq.relkind = 'S'
    WHERE d.classid = 'pg_catalog.pg_attrdef'::regclass
      AND d.refclassid = 'pg_catalog.pg_class'::regclass
)
SELECT ns.nspname::text AS schema, sq.relname::text AS sequence, tbl.relname::text AS table,
       att.attname::text AS column, ps.last_value, seq.seqstart AS start_value,
       seq.seqmin AS min_value, seq.seqmax AS max_value,
       seq.seqincrement AS increment, seq.seqcycle AS cycle
FROM associations a
JOIN pg_catalog.pg_class sq ON sq.oid = a.seq_oid
JOIN pg_catalog.pg_namespace ns ON ns.oid = sq.relnamespace
JOIN pg_catalog.pg_class tbl ON tbl.oid = a.table_oid
JOIN pg_catalog.pg_attribute att ON att.attrelid = a.table_oid AND att.attnum = a.attnum
JOIN pg_catalog.pg_sequence seq ON seq.seqrelid = sq.oid
LEFT JOIN pg_catalog.pg_sequences ps ON ps.schemaname = ns.nspname AND ps.sequencename = sq.relname
WHERE NOT att.attisdropped`

	lagSQL = `SELECT (CASE WHEN NOT pg_is_in_recovery() OR pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN 0
            ELSE EXTRACT (EPOCH FROM clock_timestamp() - pg_last_xact_replay_timestamp()) END)::float8 AS replication_lag`

	indexHitRateSQL = `SELECT ((sum(idx_blks_hit)) / nullif(sum(idx_blks_hit + idx_blks_read), 0))::float8 AS rate
FROM pg_statio_user_indexes`

	tableHitRateSQL = `SELECT (sum(heap_blks_hit) / nullif(sum(heap_blks_hit + heap_blks_read), 0))::float8 AS rate
FROM pg_statio_user_tables`

	locksSQL = `SELECT a.pid::int8 AS waiting_pid, blocker.pid::int8 AS blocking_pid,
       EXTRACT(EPOCH FROM clock_timestamp() - locks.waitstart)::float8 AS wait_seconds
FROM pg_catalog.pg_stat_activity a
CROSS JOIN LATERAL unnest(pg_catalog.pg_blocking_pids(a.pid)) AS blocker(pid)
LEFT JOIN LATERAL (
    SELECT min((to_jsonb(l)->>'waitstart')::timestamptz) AS waitstart
    FROM pg_catalog.pg_locks l WHERE l.pid = a.pid AND NOT l.granted
) locks ON true
WHERE a.datid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
ORDER BY locks.waitstart ASC NULLS LAST, a.pid, blocker.pid
LIMIT $1`

	invalidConstraintsSQL = `SELECT con.conname::text AS name, nsp.nspname::text AS schema, rel.relname::text AS table,
       fnsp.nspname::text AS referenced_schema, frel.relname::text AS referenced_table
FROM pg_catalog.pg_constraint con
INNER JOIN pg_catalog.pg_class rel ON rel.oid = con.conrelid
LEFT JOIN pg_catalog.pg_class frel ON frel.oid = con.confrelid
LEFT JOIN pg_catalog.pg_namespace nsp ON nsp.oid = con.connamespace
LEFT JOIN pg_catalog.pg_namespace fnsp ON fnsp.oid = frel.relnamespace
WHERE con.convalidated = 'f'`

	// Without pg_read_all_stats other users' sessions come back with NULL state and backend_type instead of an
	// error. Background workers (autovacuum) have no user and are not sessions, so they are left out of the hidden.
	longTransactionsSQL = `SELECT a.pid::int8, a.state, a.usename::text, a.application_name,
       EXTRACT(EPOCH FROM clock_timestamp() - a.xact_start)::float8 AS xact_seconds,
       EXTRACT(EPOCH FROM clock_timestamp() - a.state_change)::float8 AS state_seconds,
       (a.state IS NULL AND a.backend_type IS NULL AND a.usesysid IS NOT NULL) AS hidden
FROM pg_catalog.pg_stat_activity a
WHERE a.datname = current_database()
  AND a.pid <> pg_backend_pid()
  AND ((a.backend_type = 'client backend' AND a.xact_start IS NOT NULL)
       OR (a.state IS NULL AND a.backend_type IS NULL AND a.usesysid IS NOT NULL))
ORDER BY a.xact_start ASC NULLS LAST, a.pid`

	// xmin_age is the age of the prepared transaction's own xid, a lower bound on what it holds back.
	preparedSQL = `SELECT gid, database::text, age(transaction)::int8 AS xmin_age,
       EXTRACT(EPOCH FROM clock_timestamp() - prepared)::float8 AS age_seconds
FROM pg_catalog.pg_prepared_xacts
ORDER BY prepared, gid`

	xminSlotsSQL = `SELECT slot_name::text, database::text, active, GREATEST(age(xmin), age(catalog_xmin))::int8 AS xmin_age
FROM pg_catalog.pg_replication_slots
WHERE xmin IS NOT NULL OR catalog_xmin IS NOT NULL
ORDER BY slot_name`

	deadTuplesSQL = `SELECT schemaname::text AS schema, relname::text AS table,
       n_dead_tup AS dead_tuples, n_live_tup AS live_tuples,
       (100.0 * n_dead_tup / NULLIF(n_live_tup + n_dead_tup, 0))::float8 AS dead_percent,
       EXTRACT(EPOCH FROM clock_timestamp() - GREATEST(last_vacuum, last_autovacuum))::float8 AS seconds_since_vacuum
FROM pg_catalog.pg_stat_user_tables
WHERE n_dead_tup >= $1
  AND 100.0 * n_dead_tup / NULLIF(n_live_tup + n_dead_tup, 0) >= $2
ORDER BY n_dead_tup DESC, schemaname, relname`

	activitySQL = `SELECT deadlocks, temp_files, temp_bytes, xact_commit, xact_rollback, conflicts,
       checksum_failures, stats_reset, EXTRACT(EPOCH FROM clock_timestamp() - stats_reset)::float8 AS seconds_since_reset
FROM pg_catalog.pg_stat_database
WHERE datname = current_database()`

	// PostgreSQL 17 moved the checkpoint counters out of pg_stat_bgwriter.
	checkpointerSQL = `SELECT num_timed AS timed, num_requested AS requested, stats_reset,
       EXTRACT(EPOCH FROM clock_timestamp() - stats_reset)::float8 AS seconds_since_reset
FROM pg_catalog.pg_stat_checkpointer`

	bgwriterSQL = `SELECT checkpoints_timed AS timed, checkpoints_req AS requested, stats_reset,
       EXTRACT(EPOCH FROM clock_timestamp() - stats_reset)::float8 AS seconds_since_reset
FROM pg_catalog.pg_stat_bgwriter`
)

func (Health) Database(ctx context.Context, s app.Session) (string, error) {
	names, err := query(ctx, s, func(r *row) string { return get[string](r, 0) }, "SELECT current_database()::text")
	if err != nil || len(names) != 1 {
		return "", cmp.Or(err, error(errUnreadable))
	}
	return names[0], nil
}

// Check implements app.HealthReader.
func (h Health) Check(ctx context.Context, s app.Session, healthType string) ([]health.Finding, error) {
	single := func(f health.Finding, err error) ([]health.Finding, error) {
		if err != nil {
			return nil, err
		}
		return []health.Finding{f}, nil
	}
	switch healthType {
	case "index":
		return indexHealth(ctx, s)
	case "connection":
		return single(connections(ctx, s))
	case "vacuum":
		return single(wraparound(ctx, s))
	case "sequence":
		return single(sequences(ctx, s))
	case "replication":
		return single(h.replication(ctx, s))
	case "buffer":
		return bufferHealth(ctx, s)
	case "locks":
		return single(locks(ctx, s))
	case "constraint":
		return single(constraints(ctx, s))
	case "transactions":
		return transactions(ctx, s)
	case "bloat":
		return single(deadTuples(ctx, s))
	case "database":
		return single(activity(ctx, s))
	case "checkpoint":
		return single(checkpoints(ctx, s))
	}
	return nil, errors.New("unknown health type")
}

// row reads the values of one row. The first value of the wrong type sets err.
type row struct {
	values []any
	err    error
}

func get[T any](r *row, i int) T {
	var v T
	ok := i < len(r.values)
	if ok {
		v, ok = r.values[i].(T)
	}
	if !ok && r.err == nil {
		r.err = errUnreadable
	}
	return v
}

// nullable reads a value that may be NULL; nil stands for NULL.
func nullable[T any](r *row, i int) *T {
	if i < len(r.values) && r.values[i] == nil {
		return nil
	}
	return new(get[T](r, i))
}

// query runs sql and reads each row with scan.
func query[T any](ctx context.Context, s app.Session, scan func(*row) T, sql string, args ...any) ([]T, error) {
	res, err := s.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(res.Rows))
	for _, values := range res.Rows {
		r := &row{values: values}
		out = append(out, scan(r))
		if r.err != nil {
			return nil, r.err
		}
	}
	return out, nil
}

// guarded runs query in a savepoint, as the Python version caught InsufficientPrivilege: a view the role may not
// read gives ok false and no error, and the transaction goes on.
func guarded[T any](ctx context.Context, s app.Session, scan func(*row) T, sql string, args ...any) (rows []T, ok bool, err error) {
	err = s.Savepoint(ctx, func() error {
		rows, err = query(ctx, s, scan, sql, args...)
		return err
	})
	if denied(err) {
		return nil, false, nil
	}
	return rows, err == nil, err
}

// denied reports whether err is the public error of SQLSTATE 42501, insufficient_privilege.
func denied(err error) bool {
	f, ok := errors.AsType[*fault.Error](err)
	return ok && *f == *rejected("42501")
}

func indexHealth(ctx context.Context, s app.Session) ([]health.Finding, error) {
	indexes, err := query(ctx, s, func(r *row) health.Index {
		return health.Index{
			Schema: get[string](r, 0), Table: get[string](r, 1), Name: get[string](r, 2), Columns: get[string](r, 3), Using: get[string](r, 4),
			Unique: get[bool](r, 5), Primary: get[bool](r, 6), Valid: get[bool](r, 7), Expressions: nullable[string](r, 8), Predicate: nullable[string](r, 9),
		}
	}, allIndexesSQL)
	if err != nil {
		return nil, err
	}
	bloated, err := query(ctx, s, func(r *row) health.BloatedIndex {
		return health.BloatedIndex{Table: get[string](r, 0), Index: get[string](r, 1), BloatBytes: get[int64](r, 2), IndexBytes: get[int64](r, 3)}
	}, indexBloatSQL, int64(health.MinBloatBytes))
	if err != nil {
		return nil, err
	}
	unused, err := query(ctx, s, func(r *row) health.UnusedIndex {
		return health.UnusedIndex{Table: get[string](r, 0), Index: get[string](r, 1), SizeBytes: get[int64](r, 2), Scans: get[int64](r, 3), Primary: get[bool](r, 4)}
	}, unusedIndexesSQL, int64(health.MaxUnusedScans))
	if err != nil {
		return nil, err
	}
	return []health.Finding{
		health.InvalidIndexes(indexes), health.DuplicateIndexes(indexes), health.IndexBloat(bloated), health.UnusedIndexes(unused),
	}, nil
}

func connections(ctx context.Context, s app.Session) (health.Finding, error) {
	counts, err := query(ctx, s, func(r *row) [3]int64 { return [3]int64{get[int64](r, 0), get[int64](r, 1), get[int64](r, 2)} }, connectionsSQL)
	if err != nil || len(counts) != 1 {
		return health.Finding{}, cmp.Or(err, error(errUnreadable))
	}
	return health.Connections(counts[0][0], counts[0][1], counts[0][2]), nil
}

func wraparound(ctx context.Context, s app.Session) (health.Finding, error) {
	tables, err := query(ctx, s, func(r *row) health.WraparoundTable {
		return health.WraparoundTable{Schema: get[string](r, 0), Table: get[string](r, 1), Left: get[int64](r, 2)}
	}, wraparoundSQL, int64(health.WraparoundMax), int64(health.WraparoundThreshold))
	return health.Wraparound(tables), err
}

func sequences(ctx context.Context, s app.Session) (health.Finding, error) {
	found, err := query(ctx, s, func(r *row) health.Sequence {
		return health.Sequence{
			Schema: get[string](r, 0), Sequence: get[string](r, 1), Table: get[string](r, 2), Column: get[string](r, 3), Last: nullable[int64](r, 4),
			Start: get[int64](r, 5), Min: get[int64](r, 6), Max: get[int64](r, 7), Increment: get[int64](r, 8), Cycle: get[bool](r, 9),
		}
	}, sequencesHealthSQL)
	return health.Sequences(found), err
}

func (h Health) replication(ctx context.Context, s app.Session) (health.Finding, error) {
	var r health.Replication
	replica, err := query(ctx, s, func(r *row) bool { return get[bool](r, 0) }, "SELECT pg_is_in_recovery()")
	if err != nil || len(replica) != 1 {
		return health.Finding{}, cmp.Or(err, error(errUnreadable))
	}
	r.Replica = replica[0]
	lag := func() (*float64, bool, error) {
		lags, ok, err := guarded(ctx, s, func(r *row) *float64 { return nullable[float64](r, 0) }, lagSQL)
		if !ok || len(lags) != 1 {
			return nil, ok, err
		}
		return lags[0], ok, err
	}
	if r.Lag, r.LagVisible, err = lag(); err != nil {
		return health.Finding{}, err
	}
	senders, ok, err := guarded(ctx, s, func(r *row) bool { return get[bool](r, 0) }, "SELECT EXISTS (SELECT FROM pg_stat_replication)")
	if err != nil {
		return health.Finding{}, err
	}
	r.Replicating, r.SendersVisible = ok && senders[0], ok
	r.Slots, r.SlotsVisible, err = guarded(ctx, s, func(r *row) health.Slot {
		return health.Slot{Name: get[string](r, 0), Database: nullable[string](r, 1), Active: get[bool](r, 2)}
	}, "SELECT slot_name::text, database::text, active FROM pg_replication_slots")
	if err != nil {
		return health.Finding{}, err
	}
	if r.Replica {
		receivers, err := query(ctx, s, func(r *row) *string { return nullable[string](r, 0) }, "SELECT status FROM pg_stat_wal_receiver")
		if err != nil {
			return health.Finding{}, err
		}
		if r.Streaming = len(receivers) > 0; r.Streaming {
			r.Receiver = receivers[0]
		}
	}
	if r.NeedsRecheck() {
		select {
		case <-ctx.Done():
			return health.Finding{}, publicError(ctx, ctx.Err())
		case <-time.After(cmp.Or(h.Recheck, time.Second)):
		}
		if r.Confirmed, _, err = lag(); err != nil {
			return health.Finding{}, err
		}
	}
	return health.ReplicationStatus(r), nil
}

func bufferHealth(ctx context.Context, s app.Session) ([]health.Finding, error) {
	var out []health.Finding
	for _, c := range []struct {
		sql   string
		check func(*float64) health.Finding
	}{{indexHitRateSQL, health.IndexHitRate}, {tableHitRateSQL, health.TableHitRate}} {
		rates, err := query(ctx, s, func(r *row) *float64 { return nullable[float64](r, 0) }, c.sql)
		if err != nil {
			return nil, err
		}
		var rate *float64
		if len(rates) > 0 {
			rate = rates[0]
		}
		out = append(out, c.check(rate))
	}
	return out, nil
}

func locks(ctx context.Context, s app.Session) (health.Finding, error) {
	pairs, err := query(ctx, s, func(r *row) health.LockPair {
		return health.LockPair{Waiting: get[int64](r, 0), Blocking: get[int64](r, 1), Wait: nullable[float64](r, 2)}
	}, locksSQL, health.MaxLockPairs+1)
	return health.Locks(pairs), err
}

func constraints(ctx context.Context, s app.Session) (health.Finding, error) {
	found, err := query(ctx, s, func(r *row) health.Constraint {
		return health.Constraint{
			Name: get[string](r, 0), Schema: get[string](r, 1), Table: get[string](r, 2),
			ReferencedSchema: nullable[string](r, 3), ReferencedTable: nullable[string](r, 4),
		}
	}, invalidConstraintsSQL)
	return health.InvalidConstraints(found), err
}

func transactions(ctx context.Context, s app.Session) ([]health.Finding, error) {
	sessions, err := query(ctx, s, func(r *row) health.Transaction {
		return health.Transaction{
			PID: get[int64](r, 0), State: nullable[string](r, 1), User: nullable[string](r, 2), Application: nullable[string](r, 3),
			XactSeconds: nullable[float64](r, 4), StateSeconds: nullable[float64](r, 5), Hidden: get[bool](r, 6),
		}
	}, longTransactionsSQL)
	if err != nil {
		return nil, err
	}
	holders, err := xminHolders(ctx, s)
	if err != nil {
		return nil, err
	}
	return []health.Finding{health.LongTransactions(sessions), holders}, nil
}

func xminHolders(ctx context.Context, s app.Session) (health.Finding, error) {
	prepared, ok, err := guarded(ctx, s, func(r *row) health.PreparedTransaction {
		return health.PreparedTransaction{ID: get[string](r, 0), Database: get[string](r, 1), XminAge: get[int64](r, 2), AgeSeconds: get[float64](r, 3)}
	}, preparedSQL)
	if err != nil || !ok {
		return health.XminHolders(nil, nil, "pg_prepared_xacts"), err
	}
	slots, ok, err := guarded(ctx, s, func(r *row) health.XminSlot {
		return health.XminSlot{Name: get[string](r, 0), Database: nullable[string](r, 1), Active: get[bool](r, 2), XminAge: get[int64](r, 3)}
	}, xminSlotsSQL)
	if err != nil || !ok {
		return health.XminHolders(nil, nil, "pg_replication_slots"), err
	}
	return health.XminHolders(prepared, slots, ""), nil
}

func deadTuples(ctx context.Context, s app.Session) (health.Finding, error) {
	tables, ok, err := guarded(ctx, s, func(r *row) health.DeadTable {
		return health.DeadTable{
			Schema: get[string](r, 0), Table: get[string](r, 1), Dead: get[int64](r, 2), Live: get[int64](r, 3),
			DeadPercent: get[float64](r, 4), SinceVacuum: nullable[float64](r, 5),
		}
	}, deadTuplesSQL, int64(health.MinDeadTuples), health.MinDeadPercent)
	return health.DeadTuples(tables, ok), err
}

func activity(ctx context.Context, s app.Session) (health.Finding, error) {
	rows, _, err := guarded(ctx, s, func(r *row) health.Activity {
		return health.Activity{
			Deadlocks: get[int64](r, 0), TempFiles: get[int64](r, 1), TempBytes: get[int64](r, 2), Commits: get[int64](r, 3), Rollbacks: get[int64](r, 4),
			Conflicts: get[int64](r, 5), ChecksumFailures: nullable[int64](r, 6), StatsReset: nullable[time.Time](r, 7), SinceReset: nullable[float64](r, 8),
		}
	}, activitySQL)
	if err != nil || len(rows) == 0 {
		return health.DatabaseActivity(nil), err
	}
	return health.DatabaseActivity(&rows[0]), nil
}

func checkpoints(ctx context.Context, s app.Session) (health.Finding, error) {
	var stats []health.CheckpointStats
	err := s.Savepoint(ctx, func() error {
		versions, err := query(ctx, s, func(r *row) int32 { return get[int32](r, 0) }, "SELECT current_setting('server_version_num')::int")
		if err != nil || len(versions) != 1 {
			return cmp.Or(err, error(errUnreadable))
		}
		sql := bgwriterSQL
		if versions[0] >= 170000 {
			sql = checkpointerSQL
		}
		stats, err = query(ctx, s, func(r *row) health.CheckpointStats {
			return health.CheckpointStats{
				Timed: get[int64](r, 0), Requested: get[int64](r, 1), StatsReset: nullable[time.Time](r, 2), SinceReset: nullable[float64](r, 3),
			}
		}, sql)
		return err
	})
	if denied(err) || err == nil && len(stats) == 0 {
		return health.Checkpoints(nil), nil
	}
	if err != nil {
		return health.Finding{}, err
	}
	return health.Checkpoints(&stats[0]), nil
}
