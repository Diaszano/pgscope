package health

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const mib = 1024 * 1024

type m = map[string]any

// want checks the status and the summary of f; an empty summary is not checked.
func want(t *testing.T, f Finding, check string, status Status, summary string) {
	t.Helper()
	if f.Check != check || f.Status != status || summary != "" && f.Summary != summary {
		t.Errorf("got %s %s %q, want %s %s %q", f.Check, f.Status, f.Summary, check, status, summary)
	}
}

func wantMap(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", name, got, want)
	}
}

func index(name, columns string) Index {
	return Index{Schema: "public", Table: "orders", Name: name, Columns: columns, Using: "btree", Valid: true}
}

func TestInvalidIndexes(t *testing.T) {
	f := InvalidIndexes([]Index{index("idx_a", "a")})
	want(t, f, "index.invalid", OK, "No invalid indexes found.")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(0)})
	wantMap(t, "items", f.Items, []map[string]any{})

	bad := index("idx_a", "a")
	bad.Valid = false
	f = InvalidIndexes([]Index{bad})
	want(t, f, "index.invalid", Warning, "Invalid indexes found: idx_a on orders is invalid.")
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_a", "table": "orders"}})
}

func TestDuplicateIndexes(t *testing.T) {
	want(t, DuplicateIndexes([]Index{index("idx_a", "a"), index("idx_b", "b")}), "index.duplicate", OK, "No duplicate indexes found.")

	f := DuplicateIndexes([]Index{index("idx_a", "a"), index("idx_ab", "a, b")})
	want(t, f, "index.duplicate", Warning, "Duplicate indexes found:\nIndex 'idx_a' on table 'orders' is covered by index 'idx_ab'")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(1)})
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_a", "table": "orders", "covered_by": "idx_ab"}})

	// Two equal indexes: only the one with the larger name is reported.
	f = DuplicateIndexes([]Index{index("idx_b", `"a"`), index("idx_a", "a")})
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_b", "table": "orders", "covered_by": "idx_a"}})

	unique := index("uq", "a")
	unique.Unique = true
	other := index("idx_x", "a")
	other.Table = "other"
	partial := index("idx_p", "a) WHERE (a > 0")
	partial.Predicate = new("{OPEXPR}")
	f = DuplicateIndexes([]Index{unique, index("idx_z", "a"), other, partial})
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_z", "table": "orders", "covered_by": "uq"}})
}

func TestIndexBloat(t *testing.T) {
	f := IndexBloat(nil)
	want(t, f, "index.bloat", OK, "No bloated indexes found.")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(0), "min_size_bytes": int64(104857600)})

	f = IndexBloat([]BloatedIndex{{Index: "idx_a", Table: "orders", BloatBytes: 150 * mib, IndexBytes: 300 * mib}})
	want(t, f, "index.bloat", Warning, "Bloated indexes found:\nIndex 'idx_a' on table 'orders' has 150.0MB bloat out of 300.0MB total size")
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_a", "table": "orders", "bloat_bytes": int64(150 * mib), "total_bytes": int64(300 * mib)}})
}

func TestUnusedIndexes(t *testing.T) {
	f := UnusedIndexes(nil)
	want(t, f, "index.unused", OK, "No unused indexes found.")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(0), "max_scans": int64(50)})

	f = UnusedIndexes([]UnusedIndex{{Index: "idx_a", Table: "orders", Scans: 3, SizeBytes: 2 * mib}})
	want(t, f, "index.unused", Warning, "Rarely used indexes found:\nIndex 'idx_a' on table 'orders' has only been scanned 3 times and uses 2.0MB of space")
	wantMap(t, "items", f.Items, []map[string]any{{"index": "idx_a", "table": "orders", "index_scans": int64(3), "size_bytes": int64(2 * mib)}})

	f = UnusedIndexes([]UnusedIndex{{Index: "orders_pkey", Table: "orders", SizeBytes: 2 * mib, Primary: true}})
	want(t, f, "index.unused", OK, "Rarely used indexes found:")
	if len(f.Items) != 0 || f.Metrics["count"] != int64(0) {
		t.Errorf("%+v", f)
	}
}

func TestConnections(t *testing.T) {
	f := Connections(91, 2, 95)
	want(t, f, "connection.usage", Warning, "High connection usage: 91/95 clients (95.8%), 2 idle in transaction")
	if f.Scope != "instance" {
		t.Error(f.Scope)
	}
	wantMap(t, "metrics", f.Metrics, m{
		"clients": int64(91), "capacity": int64(95), "percent": 100 * 91 / 95.0, "idle_in_transaction": int64(2),
		"threshold_percent": int64(90), "max_idle_in_transaction": int64(100),
	})
	want(t, Connections(10, 0, 95), "connection.usage", OK, "Connections healthy: 10/95 clients (10.5%), 0 idle in transaction")
	want(t, Connections(10, 101, 95), "connection.usage", Warning, "Connections healthy; high idle in transaction: 10/95 clients (10.5%), 101 idle in transaction")
	want(t, Connections(0, 0, 0), "connection.usage", Warning, "High connection usage: 0/0 clients (100.0%), 0 idle in transaction")
}

func TestWraparound(t *testing.T) {
	healthy := m{"count": int64(0), "threshold": int64(10000000), "critical_threshold": int64(5_000_000)}
	f := Wraparound([]WraparoundTable{{"public", "t", 2_000_000_000}})
	want(t, f, "vacuum.wraparound", OK, "All tables have healthy transaction ID age.")
	wantMap(t, "metrics", f.Metrics, healthy)
	want(t, Wraparound(nil), "vacuum.wraparound", OK, "No tables found with transaction ID wraparound danger.")

	f = Wraparound([]WraparoundTable{{"public", "ok_t", 2_000_000_000}, {"public", "old", 5_000_000}})
	want(t, f, "vacuum.wraparound", Warning, "Tables approaching transaction ID wraparound:\n"+
		"Table 'public.old' has 5,000,000 transactions remaining before wraparound (threshold: 10,000,000)")
	wantMap(t, "items", f.Items, []map[string]any{{"schema": "public", "table": "old", "transactions_left": int64(5_000_000)}})

	for left, status := range map[int64]Status{6_000_000: Warning, 5_000_000: Warning, 4_999_999: Critical} {
		f := Wraparound([]WraparoundTable{{"public", "old", left}})
		want(t, f, "vacuum.wraparound", status, "Tables approaching transaction ID wraparound:\n"+
			fmt.Sprintf("Table 'public.old' has %s transactions remaining before wraparound (threshold: 10,000,000)", thousands(left)))
	}
}

func sequence(name string, last *int64) Sequence {
	return Sequence{Schema: "public", Sequence: name, Table: "orders", Column: "id", Last: last, Start: 1, Min: 1, Max: 10000, Increment: 1}
}

func TestSequences(t *testing.T) {
	f := Sequences([]Sequence{sequence("full_seq", new(int64(9900))), sequence("hidden_seq", nil), sequence("fine_seq", new(int64(10)))})
	want(t, f, "sequence.capacity", Warning, "Sequence 'public.full_seq' used for orders.id: 99.0% used, 100 advances remaining.\n"+
		"Sequence 'public.hidden_seq': last value unavailable or not yet called.\n"+
		"Values may include preallocated sequence cache entries.")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(2), "over_threshold": int64(1), "unreadable": int64(1), "threshold_percent": 90.0})
	wantMap(t, "items", f.Items, []map[string]any{
		{"schema": "public", "sequence": "full_seq", "table": "orders", "column": "id", "percent_used": f.Items[0]["percent_used"], "advances_remaining": int64(100)},
		{"schema": "public", "sequence": "hidden_seq", "table": "orders", "column": "id", "percent_used": nil, "advances_remaining": nil},
	})
	if p := f.Items[0]["percent_used"].(float64); p < 98.99 || p > 99.01 {
		t.Errorf("percent_used = %v", p)
	}

	f = Sequences([]Sequence{sequence("hidden_seq", nil)})
	if f.Status != Unavailable || len(f.Items) != 1 || f.Metrics["over_threshold"] != int64(0) || f.Metrics["unreadable"] != int64(1) {
		t.Errorf("%+v", f)
	}
	f = Sequences([]Sequence{sequence("fine_seq", new(int64(10)))})
	want(t, f, "sequence.capacity", OK, "All sequences have healthy usage levels.")
	if len(f.Items) != 0 {
		t.Error(f.Items)
	}
	want(t, Sequences(nil), "sequence.capacity", OK, "No sequences found in the database.")

	// The last value of either direction is exhausted; a value before the start is healthy.
	for _, s := range []Sequence{
		{Last: new(int64(99)), Start: 99, Min: 1, Max: 100, Increment: 10},
		{Last: new(int64(2)), Start: 2, Min: 1, Max: 100, Increment: -10},
	} {
		if f := Sequences([]Sequence{s}); !strings.Contains(f.Summary, "100.0% used") || !strings.Contains(f.Summary, "0 advances remaining") {
			t.Errorf("%+v: %s", s, f.Summary)
		}
	}
	for _, s := range []Sequence{
		{Last: new(int64(2)), Start: 90, Min: 1, Max: 100, Increment: 1},
		{Last: new(int64(98)), Start: 10, Min: 1, Max: 100, Increment: -1},
	} {
		want(t, Sequences([]Sequence{s}), "sequence.capacity", OK, "All sequences have healthy usage levels.")
	}

	// The whole bigint range does not overflow.
	f = Sequences([]Sequence{{
		Schema: "s", Sequence: "q", Table: "t", Column: "c", Last: new(int64(9223372036854775000)), Start: -9223372036854775808,
		Min: -9223372036854775808, Max: 9223372036854775807, Increment: 1, Cycle: true,
	}})
	want(t, f, "sequence.capacity", Warning, "Sequence 's.q' used for t.c: 100.0% used, 807 advances remaining (cycles).\n"+
		"Values may include preallocated sequence cache entries.")
}

var streaming = new("streaming")

func replication(replica bool, lag *float64, replicating bool, slots []Slot) Replication {
	return Replication{Replica: replica, Lag: lag, Replicating: replicating, Slots: slots, LagVisible: true, SlotsVisible: true, SendersVisible: true}
}

func TestReplicationInactiveSlotWarns(t *testing.T) {
	f := ReplicationStatus(replication(false, new(0.0), true, []Slot{{"live", new("app"), true}, {"stale", new("app"), false}}))
	want(t, f, "replication.status", Warning, "This is a primary database.\nHas active replicas connected.\n\nActive replication slots:\n- live (database: app)\n"+
		"\nInactive replication slots:\n- stale (database: app)")
	wantMap(t, "metrics", f.Metrics, m{
		"is_replica": false, "lag_seconds": 0.0, "active_slots": int64(1), "inactive_slots": int64(1), "lag_visible": true, "slots_visible": true,
		"senders_visible": true, "lag_warning_seconds": 60.0, "lag_critical_seconds": 600.0, "lag_confirmed_seconds": nil,
	})
	wantMap(t, "items", f.Items, []map[string]any{
		{"slot_name": "live", "database": "app", "active": true}, {"slot_name": "stale", "database": "app", "active": false},
	})
	f = ReplicationStatus(replication(false, nil, false, []Slot{{"physical", nil, true}}))
	if !strings.Contains(f.Summary, "- physical (database: None)") || f.Items[0]["database"] != nil {
		t.Errorf("%+v", f)
	}
}

func TestReplicationStreamingReplicaIsOK(t *testing.T) {
	r := replication(true, new(0.0), false, nil)
	r.Streaming, r.Receiver = true, streaming
	f := ReplicationStatus(r)
	want(t, f, "replication.status", OK, "This is a replica database.\nWAL receiver status: streaming\nNo downstream replicas connected.\n"+
		"No replication lag detected.\n\nNo replication slots found.")
	if f.Metrics["is_replica"] != true {
		t.Error(f.Metrics)
	}
	r.Lag = nil // the replay timestamp is not known yet
	if f := ReplicationStatus(r); f.Status != OK || strings.Contains(f.Summary, "Replication lag:") {
		t.Errorf("%+v", f)
	}
}

func TestReplicationWithoutPrivilegeIsUnavailable(t *testing.T) {
	r := replication(false, new(0.0), false, nil)
	r.SlotsVisible, r.SendersVisible = false, false
	want(t, ReplicationStatus(r), "replication.status", Unavailable, "This is a primary database.\nNo active replicas connected.\n\nNo replication slots found.")

	// A visible inactive slot still warns.
	r = replication(false, new(0.0), false, []Slot{{"stale", new("app"), false}})
	r.SendersVisible = false
	want(t, ReplicationStatus(r), "replication.status", Warning, "")
}

func TestReplicaLagSetsStatusWhenStreaming(t *testing.T) {
	for lag, status := range map[float64]Status{59: OK, 60: Warning, 599: Warning, 600: Critical, 700: Critical} {
		r := replication(true, &lag, false, nil)
		r.Streaming, r.Receiver = true, streaming
		r.Confirmed = r.Lag
		f := ReplicationStatus(r)
		if f.Status != status || !strings.Contains(f.Summary, fmt.Sprintf("Replication lag: %.1f seconds", lag)) {
			t.Errorf("lag %v: %s %q", lag, f.Status, f.Summary)
		}
	}
}

func TestReplicationLagWithoutStreamingOrOnPrimaryKeepsStatus(t *testing.T) {
	f := ReplicationStatus(replication(true, new(700.0), false, nil))
	if f.Status != OK || f.Metrics["lag_seconds"] != 700.0 || !strings.Contains(f.Summary, "No streaming WAL receiver; recovery may use archived WAL.") {
		t.Errorf("%+v", f)
	}
	want(t, ReplicationStatus(replication(false, new(700.0), true, nil)), "replication.status", OK, "")
}

func TestReplicationRecheck(t *testing.T) {
	r := replication(true, new(700.0), false, []Slot{{"stale", new("app"), false}})
	r.Streaming, r.Receiver = true, streaming
	if !r.NeedsRecheck() {
		t.Error("no recheck")
	}
	r.Confirmed = new(700.0)
	want(t, ReplicationStatus(r), "replication.status", Critical, "") // critical wins over the inactive slot

	r.Slots = nil
	r.Confirmed = new(0.0) // the lag cleared
	f := ReplicationStatus(r)
	if f.Status != OK || f.Metrics["lag_seconds"] != 700.0 || f.Metrics["lag_confirmed_seconds"] != 0.0 || !strings.Contains(f.Summary, "Replication lag: 700.0 seconds") {
		t.Errorf("%+v", f)
	}
	r.Confirmed = new(90.0) // the smaller of two samples
	want(t, ReplicationStatus(r), "replication.status", Warning, "")
	r.Confirmed = nil // the second sample could not be read
	want(t, ReplicationStatus(r), "replication.status", OK, "")

	r.Lag = new(5.0)
	if r.NeedsRecheck() {
		t.Error("a small lag is rechecked")
	}
	r.Lag, r.Streaming = new(700.0), false
	if r.NeedsRecheck() {
		t.Error("a lag without streaming is rechecked")
	}
}

func TestHitRates(t *testing.T) {
	for _, c := range []struct {
		fn          func(*float64) Finding
		check, noun string
	}{{IndexHitRate, "buffer.index_hit_rate", "Index"}, {TableHitRate, "buffer.table_hit_rate", "Table"}} {
		good := c.fn(new(0.991))
		want(t, good, c.check, OK, c.noun+" cache hit rate: 99.1% (above 95.0% threshold)")
		if p := good.Metrics["hit_rate_percent"].(float64); p < 99.09 || p > 99.11 || good.Metrics["threshold_percent"] != 95.0 {
			t.Error(good.Metrics)
		}
		want(t, c.fn(new(0.5)), c.check, Warning, c.noun+" cache hit rate: 50.0% (below 95.0% threshold)")
		missing := c.fn(nil)
		want(t, missing, c.check, Unavailable, "No "+strings.ToLower(c.noun)+" cache statistics available.")
		wantMap(t, "metrics", missing.Metrics, m{"hit_rate_percent": nil, "threshold_percent": 95.0})
	}
}

func TestInvalidConstraints(t *testing.T) {
	f := InvalidConstraints(nil)
	want(t, f, "constraint.invalid", OK, "No invalid constraints found.")
	f = InvalidConstraints([]Constraint{{"fk_c", "public", "orders", new("public"), new("customers")}, {"chk", "public", "orders", nil, nil}})
	want(t, f, "constraint.invalid", Warning, "Invalid constraints found:\n"+
		"Constraint 'fk_c' on table 'public.orders' referencing 'public.customers' is invalid\n"+
		"Constraint 'chk' on table 'public.orders' is invalid")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(2)})
	wantMap(t, "items", f.Items, []map[string]any{
		{"name": "fk_c", "schema": "public", "table": "orders", "referenced_schema": "public", "referenced_table": "customers"},
		{"name": "chk", "schema": "public", "table": "orders", "referenced_schema": nil, "referenced_table": nil},
	})
}

func TestLocks(t *testing.T) {
	f := Locks(nil)
	want(t, f, "locks.blocking", OK, "No blocking sessions found.")
	if f.Truncated || len(f.Items) != 0 {
		t.Errorf("%+v", f)
	}
	f = Locks([]LockPair{{12, 34, new(2.5)}, {13, 34, nil}})
	want(t, f, "locks.blocking", Warning, "Waiting PID 12 blocked by PID 34 (wait 2.5s)\nWaiting PID 13 blocked by PID 34 (wait duration unavailable)")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(2)})
	wantMap(t, "items", f.Items, []map[string]any{
		{"waiting_pid": int64(12), "blocking_pid": int64(34), "wait_seconds": 2.5}, {"waiting_pid": int64(13), "blocking_pid": int64(34), "wait_seconds": nil},
	})

	pairs := make([]LockPair, 21)
	for i := range pairs {
		pairs[i] = LockPair{int64(100 + i), 1, new(1.0)}
	}
	f = Locks(pairs)
	if len(f.Items) != 20 || !f.Truncated || f.Metrics["count"] != nil || !strings.HasSuffix(f.Summary, "Additional blocking pairs omitted.") {
		t.Errorf("%+v", f)
	}
}

func transaction(pid int64, seconds float64, state string) Transaction {
	return Transaction{PID: pid, State: &state, User: new("app"), Application: new("api"), XactSeconds: &seconds, StateSeconds: &seconds}
}

func hidden(pid int64) Transaction { return Transaction{PID: pid, Hidden: true} }

func TestLongTransactions(t *testing.T) {
	f := LongTransactions(nil)
	want(t, f, "transactions.long_running", OK, "No long-running transactions found.")
	wantMap(t, "metrics", f.Metrics, m{
		"count": int64(0), "oldest_seconds": nil, "idle_in_transaction": int64(0), "hidden_sessions": int64(0),
		"warning_seconds": 300.0, "critical_seconds": 3600.0,
	})
	if f.Scope != "database" {
		t.Error(f.Scope)
	}
	for seconds, status := range map[float64]Status{299: OK, 300: Warning, 3599: Warning, 3600: Critical} {
		if f := LongTransactions([]Transaction{transaction(10, seconds, "active")}); f.Status != status || f.Metrics["oldest_seconds"] != seconds {
			t.Errorf("%v: %+v", seconds, f)
		}
	}

	f = LongTransactions([]Transaction{transaction(11, 4000, "idle in transaction"), transaction(12, 400, "active"), transaction(13, 5, "active")})
	want(t, f, "transactions.long_running", Critical, "Long-running transactions found:\n"+
		"PID 11 (idle in transaction, user app) has had a transaction open for 4000s\n"+
		"PID 12 (active, user app) has had a transaction open for 400s")
	if f.Metrics["count"] != int64(2) || f.Metrics["idle_in_transaction"] != int64(1) {
		t.Error(f.Metrics)
	}
	wantMap(t, "items", f.Items, []map[string]any{
		{"pid": int64(11), "state": "idle in transaction", "xact_seconds": 4000.0, "state_seconds": 4000.0, "usename": "app", "application_name": "api"},
		{"pid": int64(12), "state": "active", "xact_seconds": 400.0, "state_seconds": 400.0, "usename": "app", "application_name": "api"},
	})

	many := make([]Transaction, 21)
	for i := range many {
		many[i] = transaction(int64(100+i), float64(1000-i), "active")
	}
	f = LongTransactions(many)
	if len(f.Items) != 20 || !f.Truncated || f.Metrics["count"] != int64(21) || !strings.HasSuffix(f.Summary, "Additional transactions omitted.") {
		t.Errorf("%+v", f)
	}

	f = LongTransactions([]Transaction{hidden(20), hidden(21)})
	if f.Status != Unavailable || f.Metrics["hidden_sessions"] != int64(2) || len(f.Items) != 0 || !strings.Contains(f.Summary, "2 sessions could not be inspected") {
		t.Errorf("%+v", f)
	}
	f = LongTransactions([]Transaction{transaction(12, 400, "active"), hidden(20)})
	if f.Status != Warning || f.Metrics["hidden_sessions"] != int64(1) || !strings.Contains(f.Summary, "1 session could not be inspected") {
		t.Errorf("%+v", f)
	}
}

func TestXminHolders(t *testing.T) {
	f := XminHolders(nil, nil, "")
	want(t, f, "transactions.xmin_holders", OK, "No prepared transactions or replication slots are holding back xmin.")
	wantMap(t, "metrics", f.Metrics, m{"prepared_count": int64(0), "slot_count": int64(0), "oldest_xmin_age": nil})
	if f.Scope != "instance" {
		t.Error(f.Scope)
	}
	for seconds, status := range map[float64]Status{3599: OK, 3600: Warning} {
		f := XminHolders([]PreparedTransaction{{"tx1", "app", 500, seconds}}, nil, "")
		want(t, f, "transactions.xmin_holders", status, fmt.Sprintf("Prepared transaction 'tx1' (database: app) has been open for %.0fs, xmin age 500", seconds))
		wantMap(t, "items", f.Items, []map[string]any{{"kind": "prepared", "name": "tx1", "database": "app", "xmin_age": int64(500), "active": nil, "age_seconds": seconds}})
		wantMap(t, "metrics", f.Metrics, m{"prepared_count": int64(1), "slot_count": int64(0), "oldest_xmin_age": int64(500)})
	}
	for active, status := range map[bool]Status{true: OK, false: Warning} {
		f := XminHolders(nil, []XminSlot{{"s1", new("app"), active, 900}}, "")
		want(t, f, "transactions.xmin_holders", status, "")
		wantMap(t, "items", f.Items, []map[string]any{{"kind": "slot", "name": "s1", "database": "app", "xmin_age": int64(900), "active": active, "age_seconds": nil}})
		if f.Metrics["oldest_xmin_age"] != int64(900) {
			t.Error(f.Metrics)
		}
	}
	f = XminHolders(nil, []XminSlot{{"s1", nil, false, 1234567}}, "")
	want(t, f, "transactions.xmin_holders", Warning, "Replication slot 's1' (database: None, inactive) holds xmin age 1,234,567")
	f = XminHolders(nil, nil, "pg_prepared_xacts")
	want(t, f, "transactions.xmin_holders", Unavailable, "pg_prepared_xacts could not be read by this role.")
}

func TestDeadTuples(t *testing.T) {
	f := DeadTuples(nil, true)
	want(t, f, "bloat.dead_tuples", OK, "No tables with significant dead tuples found.")
	wantMap(t, "metrics", f.Metrics, m{"count": int64(0), "min_dead_tuples": int64(10000), "min_dead_percent": 20.0})

	f = DeadTuples([]DeadTable{{"public", "events", 20000, 0, 100, nil}, {"public", "orders", 20000, 80000, 20, new(3600.0)}}, true)
	want(t, f, "bloat.dead_tuples", Warning, "Tables with many dead tuples:\n"+
		"Table 'public.events' has 20,000 dead tuples (100.0% of rows), never vacuumed\n"+
		"Table 'public.orders' has 20,000 dead tuples (20.0% of rows), last vacuumed 3600s ago\n"+
		"Counts are statistics estimates, not page measurements.")
	wantMap(t, "items", f.Items, []map[string]any{
		{"schema": "public", "table": "events", "dead_tuples": int64(20000), "live_tuples": int64(0), "dead_percent": 100.0, "seconds_since_vacuum": nil},
		{"schema": "public", "table": "orders", "dead_tuples": int64(20000), "live_tuples": int64(80000), "dead_percent": 20.0, "seconds_since_vacuum": 3600.0},
	})

	f = DeadTuples(nil, false)
	want(t, f, "bloat.dead_tuples", Unavailable, "pg_stat_user_tables could not be read by this role.")

	tables := make([]DeadTable, 25)
	for i := range tables {
		tables[i] = DeadTable{"public", fmt.Sprintf("t%02d", i), 20000, 0, 100, nil}
	}
	f = DeadTuples(tables, true)
	if len(f.Items) != 25 || f.Metrics["count"] != int64(25) || !strings.Contains(f.Summary, "Table 'public.t19'") || strings.Contains(f.Summary, "Table 'public.t20'") ||
		!strings.HasSuffix(f.Summary, "5 more tables omitted.\nCounts are statistics estimates, not page measurements.") {
		t.Errorf("%+v", f)
	}
}

var reset = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestDatabaseActivity(t *testing.T) {
	quiet := Activity{StatsReset: &reset, SinceReset: new(86400.0)}
	f := DatabaseActivity(&quiet)
	want(t, f, "database.activity", OK, "0 deadlocks, 0 temp files (0 bytes), no transactions recorded since statistics were last reset (2026-12-01T10:00:00+00:00).")
	wantMap(t, "metrics", f.Metrics, m{
		"deadlocks": int64(0), "temp_files": int64(0), "temp_bytes": int64(0), "xact_commit": int64(0), "xact_rollback": int64(0),
		"rollback_percent": nil, "conflicts": int64(0), "checksum_failures": nil, "stats_reset": "2026-12-01T10:00:00+00:00", "seconds_since_reset": 86400.0,
	})

	a := quiet
	a.Deadlocks = 1
	want(t, DatabaseActivity(&a), "database.activity", Warning, "")
	a.ChecksumFailures = new(int64(2))
	if f := DatabaseActivity(&a); f.Status != Critical || !strings.HasPrefix(f.Summary, "Data checksum failures detected: 2. ") {
		t.Errorf("%+v", f)
	}
	a = quiet
	a.ChecksumFailures = new(int64(0))
	want(t, DatabaseActivity(&a), "database.activity", OK, "")

	a = quiet
	a.Commits, a.Rollbacks = 5000, 5000
	if f := DatabaseActivity(&a); f.Status != OK || f.Metrics["rollback_percent"] != 50.0 || !strings.Contains(f.Summary, "50.0% of 10,000 transactions rolled back") {
		t.Errorf("%+v", f)
	}

	f = DatabaseActivity(&Activity{StatsReset: new(reset.Add(1500 * time.Microsecond))})
	if f.Metrics["stats_reset"] != "2026-12-01T10:00:00.001500+00:00" {
		t.Error(f.Metrics["stats_reset"])
	}
	f = DatabaseActivity(&Activity{})
	if f.Metrics["stats_reset"] != nil || f.Metrics["seconds_since_reset"] != nil || !strings.HasSuffix(f.Summary, "since statistics were created (never reset).") {
		t.Errorf("%+v", f)
	}
	want(t, DatabaseActivity(nil), "database.activity", Unavailable, "pg_stat_database could not be read for this database.")
}

func TestCheckpoints(t *testing.T) {
	f := Checkpoints(&CheckpointStats{Timed: 6, Requested: 4, StatsReset: &reset, SinceReset: new(86400.0)})
	want(t, f, "checkpoint.pressure", OK, "Checkpoints: 6 timed, 4 requested (40.0% requested) since 2026-12-01T10:00:00+00:00.")
	if f.Scope != "instance" {
		t.Error(f.Scope)
	}
	wantMap(t, "metrics", f.Metrics, m{
		"timed": int64(6), "requested": int64(4), "requested_percent": 40.0, "stats_reset": "2026-12-01T10:00:00+00:00",
		"seconds_since_reset": 86400.0, "min_checkpoints": int64(10), "requested_warning_percent": 50.0,
	})
	if f := Checkpoints(&CheckpointStats{Timed: 5, Requested: 5}); f.Status != Warning || !strings.Contains(f.Summary, "max_wal_size") {
		t.Errorf("%+v", f)
	}
	want(t, Checkpoints(&CheckpointStats{Timed: 1, Requested: 8}), "checkpoint.pressure", OK, "")
	f = Checkpoints(&CheckpointStats{})
	want(t, f, "checkpoint.pressure", OK, "Checkpoints: 0 timed, 0 requested since statistics were created (never reset).")
	if f.Metrics["requested_percent"] != nil {
		t.Error(f.Metrics)
	}
	want(t, Checkpoints(nil), "checkpoint.pressure", Unavailable, "Checkpoint statistics could not be read by this role.")
}

func TestThousands(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", -1234567: "-1,234,567", 9223372036854775807: "9,223,372,036,854,775,807"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %s", n, got)
		}
	}
}

func TestSummariesListAtMostMaxItemsRows(t *testing.T) {
	const n = MaxItems + 50
	var invalid []Index
	var bloated []BloatedIndex
	var unused []UnusedIndex
	var wrap []WraparoundTable
	var seqs []Sequence
	var slots []Slot
	var cons []Constraint
	var slotHolders []XminSlot
	var prepared []PreparedTransaction
	for i := range n {
		name := fmt.Sprintf("x%03d", i)
		bad := index(name, name)
		bad.Valid = false
		invalid = append(invalid, bad, index(name+"_dup", name), index(name+"_cover", name+", z"))
		bloated = append(bloated, BloatedIndex{Index: name, Table: "t", BloatBytes: mib, IndexBytes: mib})
		unused = append(unused, UnusedIndex{Index: name, Table: "t"})
		wrap = append(wrap, WraparoundTable{"public", name, 1})
		seqs = append(seqs, sequence(name, nil))
		slots = append(slots, Slot{name, nil, false})
		cons = append(cons, Constraint{name, "public", "t", nil, nil})
		slotHolders = append(slotHolders, XminSlot{name, nil, true, 1})
		prepared = append(prepared, PreparedTransaction{name, "app", 1, 1})
	}
	for _, c := range []struct {
		f    Finding
		note string
	}{
		{InvalidIndexes(invalid), "50 more indexes omitted."},
		{DuplicateIndexes(invalid), "50 more indexes omitted."},
		{IndexBloat(bloated), "50 more indexes omitted."},
		{UnusedIndexes(unused), "50 more indexes omitted."},
		{Wraparound(wrap), "50 more tables omitted."},
		{Sequences(seqs), "50 more sequences omitted."},
		{ReplicationStatus(replication(false, nil, false, slots)), "50 more slots omitted."},
		{InvalidConstraints(cons), "50 more constraints omitted."},
		{XminHolders(prepared, slotHolders, ""), "200 more holders omitted."},
	} {
		lines := strings.Split(c.f.Summary, "\n")
		listed := 0
		for _, l := range lines {
			if strings.Contains(l, "x0") || strings.Contains(l, "x1") {
				listed++
			}
		}
		if listed != MaxItems || !strings.Contains(c.f.Summary, "\n"+c.note) || !c.f.Truncated {
			t.Errorf("%s: %d rows listed, truncated %v, ends %q", c.f.Check, listed, c.f.Truncated, lines[len(lines)-1])
		}
	}
}
