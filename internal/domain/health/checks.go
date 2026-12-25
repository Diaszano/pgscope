package health

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Thresholds of the checks, the defaults of the Python version.
const (
	MinBloatBytes          = 104857600 // index.bloat
	MaxUnusedScans         = 50        // index.unused
	connectionPercent      = 90
	maxIdleInTransaction   = 100
	WraparoundMax          = 2146483648 // vacuum.wraparound
	WraparoundThreshold    = 10_000_000
	wraparoundCritical     = 5_000_000
	sequenceThreshold      = 0.9
	LagWarningSeconds      = 60.0 // replication.status
	lagCriticalSeconds     = 600.0
	hitRateThreshold       = 0.95
	MaxLockPairs           = 20 // locks.blocking reads one more to know there are more
	maxSessions            = 20 // transactions.long_running
	longWarningSeconds     = 300.0
	longCriticalSeconds    = 3600.0
	preparedWarningSeconds = 3600.0
	MinDeadTuples          = 10_000 // bloat.dead_tuples
	MinDeadPercent         = 20.0
	maxTextTables          = 20
	minCheckpoints         = 10
	requestedWarnPercent   = 50.0
)

// Index is one index of pg_index. Columns is the text between the parentheses of its definition.
type Index struct {
	Schema, Table, Name, Columns, Using string
	Unique, Primary, Valid              bool
	Expressions, Predicate              *string
}

// InvalidIndexes reports the indexes that are not valid.
func InvalidIndexes(indexes []Index) Finding {
	var lines []string
	var items []map[string]any
	for _, idx := range indexes {
		if !idx.Valid {
			lines = append(lines, fmt.Sprintf("%s on %s is invalid.", idx.Name, idx.Table))
			items = append(items, map[string]any{"index": idx.Name, "table": idx.Table})
		}
	}
	if len(items) == 0 {
		return newFinding("index.invalid", OK, "No invalid indexes found.", map[string]any{"count": 0}, nil, false)
	}
	return newFinding("index.invalid", Warning, "Invalid indexes found: "+strings.Join(listed(lines, "indexes"), "\n"), map[string]any{"count": len(items)}, items, false)
}

// columns splits the columns as the Python version does: an expression with a comma is split too.
func columns(text string) []string {
	cols := strings.Split(strings.ReplaceAll(text, ") WHERE (", " WHERE "), ", ")
	for i, c := range cols {
		cols[i] = strings.Trim(c, `"`)
	}
	return cols
}

// DuplicateIndexes reports the indexes whose columns are a prefix of another index of the same table.
func DuplicateIndexes(indexes []Index) Finding {
	type duplicate struct {
		index, covering Index
		columns         []string
	}
	var found []duplicate
	for _, idx := range indexes {
		if !idx.Valid || idx.Primary || idx.Unique {
			continue
		}
		cols := columns(idx.Columns)
		for _, c := range indexes {
			if c.Schema != idx.Schema || c.Table != idx.Table || !c.Valid || c.Name == idx.Name || c.Using != idx.Using ||
				!equal(c.Expressions, idx.Expressions) || !equal(c.Predicate, idx.Predicate) {
				continue
			}
			covering := columns(c.Columns)
			if len(covering) < len(cols) || !slices.Equal(covering[:len(cols)], cols) {
				continue
			}
			if !slices.Equal(covering, cols) || idx.Name > c.Name || c.Primary || c.Unique {
				found = append(found, duplicate{idx, c, cols})
				break
			}
		}
	}
	if len(found) == 0 {
		return newFinding("index.duplicate", OK, "No duplicate indexes found.", map[string]any{"count": 0}, nil, false)
	}
	slices.SortStableFunc(found, func(a, b duplicate) int {
		return cmp.Or(strings.Compare(a.index.Table, b.index.Table), slices.Compare(a.columns, b.columns))
	})
	var lines []string
	items := make([]map[string]any, 0, len(found))
	for _, d := range found {
		lines = append(lines, fmt.Sprintf("Index '%s' on table '%s' is covered by index '%s'", d.index.Name, d.index.Table, d.covering.Name))
		items = append(items, map[string]any{"index": d.index.Name, "table": d.index.Table, "covered_by": d.covering.Name})
	}
	lines = append([]string{"Duplicate indexes found:"}, listed(lines, "indexes")...)
	return newFinding("index.duplicate", Warning, strings.Join(lines, "\n"), map[string]any{"count": len(found)}, items, false)
}

func equal(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// BloatedIndex is an index with at least MinBloatBytes of estimated bloat.
type BloatedIndex struct {
	Index, Table           string
	BloatBytes, IndexBytes int64
}

const mb = 1024 * 1024

// IndexBloat reports the bloated indexes.
func IndexBloat(indexes []BloatedIndex) Finding {
	metrics := map[string]any{"count": len(indexes), "min_size_bytes": int64(MinBloatBytes)}
	if len(indexes) == 0 {
		return newFinding("index.bloat", OK, "No bloated indexes found.", metrics, nil, false)
	}
	var lines []string
	items := make([]map[string]any, 0, len(indexes))
	for _, idx := range indexes {
		lines = append(lines, fmt.Sprintf("Index '%s' on table '%s' has %.1fMB bloat out of %.1fMB total size",
			idx.Index, idx.Table, float64(idx.BloatBytes)/mb, float64(idx.IndexBytes)/mb))
		items = append(items, map[string]any{"index": idx.Index, "table": idx.Table, "bloat_bytes": idx.BloatBytes, "total_bytes": idx.IndexBytes})
	}
	lines = append([]string{"Bloated indexes found:"}, listed(lines, "indexes")...)
	return newFinding("index.bloat", Warning, strings.Join(lines, "\n"), metrics, items, false)
}

// UnusedIndex is a non-unique index scanned at most MaxUnusedScans times.
type UnusedIndex struct {
	Index, Table     string
	Scans, SizeBytes int64
	Primary          bool
}

// UnusedIndexes reports the rarely used indexes other than primary keys.
func UnusedIndexes(rows []UnusedIndex) Finding {
	if len(rows) == 0 {
		return newFinding("index.unused", OK, "No unused indexes found.", map[string]any{"count": 0, "max_scans": int64(MaxUnusedScans)}, nil, false)
	}
	var lines []string
	var items []map[string]any
	for _, idx := range rows {
		if idx.Primary {
			continue
		}
		lines = append(lines, fmt.Sprintf("Index '%s' on table '%s' has only been scanned %d times and uses %.1fMB of space",
			idx.Index, idx.Table, idx.Scans, float64(idx.SizeBytes)/mb))
		items = append(items, map[string]any{"index": idx.Index, "table": idx.Table, "index_scans": idx.Scans, "size_bytes": idx.SizeBytes})
	}
	// Only primary keys keep the heading in the text, as in the Python version.
	status := OK
	if len(items) > 0 {
		status = Warning
	}
	lines = append([]string{"Rarely used indexes found:"}, listed(lines, "indexes")...)
	return newFinding("index.unused", status, strings.Join(lines, "\n"), map[string]any{"count": len(items), "max_scans": int64(MaxUnusedScans)}, items, false)
}

// Connections reports the client connections against the capacity of the server.
func Connections(total, idle, capacity int64) Finding {
	percent := 100.0
	if capacity > 0 {
		percent = 100 * float64(total) / float64(capacity)
	}
	high, idleHigh := percent >= connectionPercent, idle > maxIdleInTransaction
	status, text := OK, "Connections healthy"
	if high {
		text = "High connection usage"
	}
	if idleHigh {
		text += "; high idle in transaction"
	}
	if high || idleHigh {
		status = Warning
	}
	return newFinding("connection.usage", status, fmt.Sprintf("%s: %d/%d clients (%.1f%%), %d idle in transaction", text, total, capacity, percent, idle),
		map[string]any{
			"clients": total, "capacity": capacity, "percent": percent, "idle_in_transaction": idle,
			"threshold_percent": int64(connectionPercent), "max_idle_in_transaction": int64(maxIdleInTransaction),
		}, nil, false)
}

// WraparoundTable is a table with fewer than WraparoundThreshold transactions left before wraparound.
type WraparoundTable struct {
	Schema, Table string
	Left          int64
}

// Wraparound reports the tables close to transaction ID wraparound.
func Wraparound(tables []WraparoundTable) Finding {
	healthy := map[string]any{"count": 0, "threshold": int64(WraparoundThreshold), "critical_threshold": int64(wraparoundCritical)}
	if len(tables) == 0 {
		return newFinding("vacuum.wraparound", OK, "No tables found with transaction ID wraparound danger.", healthy, nil, false)
	}
	tables = slices.Clone(tables)
	slices.SortStableFunc(tables, func(a, b WraparoundTable) int { return cmp.Compare(a.Left, b.Left) })
	var lines []string
	var items []map[string]any
	status := Warning
	for _, t := range tables {
		if t.Left >= WraparoundThreshold {
			continue
		}
		if t.Left < wraparoundCritical {
			status = Critical
		}
		lines = append(lines, fmt.Sprintf("Table '%s.%s' has %s transactions remaining before wraparound (threshold: %s)",
			t.Schema, t.Table, thousands(t.Left), thousands(WraparoundThreshold)))
		items = append(items, map[string]any{"schema": t.Schema, "table": t.Table, "transactions_left": t.Left})
	}
	if len(items) == 0 {
		return newFinding("vacuum.wraparound", OK, "All tables have healthy transaction ID age.", healthy, nil, false)
	}
	lines = append([]string{"Tables approaching transaction ID wraparound:"}, listed(lines, "tables")...)
	return newFinding("vacuum.wraparound", status, strings.Join(lines, "\n"),
		map[string]any{"count": len(items), "threshold": int64(WraparoundThreshold), "critical_threshold": int64(wraparoundCritical)}, items, false)
}

// Sequence is a sequence owned by or used as the default of a column. Last is nil when it cannot be read or
// was never called.
type Sequence struct {
	Schema, Sequence, Table, Column string
	Last                            *int64
	Start, Min, Max, Increment      int64
	Cycle                           bool
}

// Sequences reports the sequences that used most of their values.
func Sequences(sequences []Sequence) Finding {
	metrics := map[string]any{"count": 0, "over_threshold": 0, "unreadable": 0, "threshold_percent": sequenceThreshold * 100}
	if len(sequences) == 0 {
		return newFinding("sequence.capacity", OK, "No sequences found in the database.", metrics, nil, false)
	}
	var lines []string
	var items []map[string]any
	over := 0
	for _, s := range sequences {
		name := s.Schema + "." + s.Sequence
		item := map[string]any{"schema": s.Schema, "sequence": s.Sequence, "table": s.Table, "column": s.Column}
		if s.Last == nil {
			lines = append(lines, fmt.Sprintf("Sequence '%s': last value unavailable or not yet called.", name))
			item["percent_used"], item["advances_remaining"] = nil, nil
			items = append(items, item)
			continue
		}
		limit := s.Max
		if s.Increment < 0 {
			limit = s.Min
		}
		// Big integers: the distance between the limits of a bigint sequence does not fit in an int64.
		total := new(big.Int).Add(floorDiv(diff(limit, s.Start), s.Increment), big.NewInt(1))
		remaining := floorDiv(diff(limit, *s.Last), s.Increment)
		if remaining.Sign() < 0 {
			remaining.SetInt64(0)
		}
		fraction, _ := new(big.Rat).SetFrac(remaining, total).Float64()
		used := max(0, min(1, 1-fraction))
		if used < sequenceThreshold {
			continue
		}
		cycle := ""
		if s.Cycle {
			cycle = " (cycles)"
		}
		// Over the threshold, remaining is at most a tenth of 2^64, so it fits in an int64.
		lines = append(lines, fmt.Sprintf("Sequence '%s' used for %s.%s: %.1f%% used, %s advances remaining%s.",
			name, s.Table, s.Column, used*100, thousands(remaining.Int64()), cycle))
		item["percent_used"], item["advances_remaining"] = used*100, remaining.Int64()
		items = append(items, item)
		over++
	}
	if len(lines) == 0 {
		return newFinding("sequence.capacity", OK, "All sequences have healthy usage levels.", metrics, nil, false)
	}
	lines = append(listed(lines, "sequences"), "Values may include preallocated sequence cache entries.")
	status := Unavailable
	if over > 0 {
		status = Warning
	}
	metrics["count"], metrics["over_threshold"], metrics["unreadable"] = len(items), over, len(items)-over
	return newFinding("sequence.capacity", status, strings.Join(lines, "\n"), metrics, items, false)
}

func diff(a, b int64) *big.Int { return new(big.Int).Sub(big.NewInt(a), big.NewInt(b)) }

// floorDiv divides rounding down, as Python's // does; big.Int.Div rounds so that the remainder is positive.
func floorDiv(a *big.Int, b int64) *big.Int {
	d := big.NewInt(b)
	if b < 0 {
		a, d = new(big.Int).Neg(a), d.Neg(d)
	}
	return new(big.Int).Div(a, d)
}

// Slot is a replication slot. Database is nil for a physical slot.
type Slot struct {
	Name     string
	Database *string
	Active   bool
}

// Replication is what the replication views show. A view the role may not read leaves its Visible field false.
type Replication struct {
	Replica     bool
	Lag         *float64 // seconds since the last replayed commit; 0 on a primary
	Receiver    *string  // status of the WAL receiver; nil when there is none
	Streaming   bool     // whether the WAL receiver has a row
	Replicating bool     // whether pg_stat_replication has a row
	Slots       []Slot
	// LagVisible, SlotsVisible and SendersVisible are false when the role may not read that view.
	LagVisible, SlotsVisible, SendersVisible bool
	Confirmed                                *float64 // the second sample of the lag, read when NeedsRecheck
}

// NeedsRecheck reports whether the lag needs a second sample: after an idle primary, one fresh commit looks like
// a long lag until it is replayed.
func (r Replication) NeedsRecheck() bool {
	return r.Streaming && r.Lag != nil && *r.Lag >= LagWarningSeconds
}

// ReplicationStatus reports the role of the server, its lag and its replication slots.
func ReplicationStatus(r Replication) Finding {
	var lines []string
	if r.Replica {
		lines = append(lines, "This is a replica database.")
		if r.Streaming {
			lines = append(lines, "WAL receiver status: "+python(r.Receiver))
		} else {
			lines = append(lines, "No streaming WAL receiver; recovery may use archived WAL.")
		}
		lines = append(lines, map[bool]string{true: "Has active downstream replicas.", false: "No downstream replicas connected."}[r.Replicating])
		switch {
		case r.Lag == nil:
		case *r.Lag == 0:
			lines = append(lines, "No replication lag detected.")
		default:
			lines = append(lines, fmt.Sprintf("Replication lag: %.1f seconds", *r.Lag))
		}
	} else {
		lines = append(lines, "This is a primary database.",
			map[bool]string{true: "Has active replicas connected.", false: "No active replicas connected."}[r.Replicating])
	}
	inactive := 0
	var active, idle []string
	items := make([]map[string]any, 0, len(r.Slots))
	for _, s := range r.Slots {
		line := fmt.Sprintf("- %s (database: %s)", s.Name, python(s.Database))
		if s.Active {
			active = append(active, line)
		} else {
			idle = append(idle, line)
			inactive++
		}
		items = append(items, map[string]any{"slot_name": s.Name, "database": s.Database, "active": s.Active})
	}
	if len(active) > 0 {
		lines = append(append(lines, "\nActive replication slots:"), listed(active, "slots")...)
	}
	if len(idle) > 0 {
		lines = append(append(lines, "\nInactive replication slots:"), listed(idle, "slots")...)
	}
	if len(r.Slots) == 0 {
		lines = append(lines, "\nNo replication slots found.")
	}

	// Without a streaming receiver the replay delay grows while the primary is idle, so it cannot judge health.
	var lag *float64
	if r.NeedsRecheck() {
		if r.Confirmed != nil {
			lag = new(min(*r.Lag, *r.Confirmed))
		}
	} else if r.Streaming {
		lag = r.Lag
	}
	status := OK
	switch {
	case lag != nil && *lag >= lagCriticalSeconds:
		status = Critical
	case inactive > 0 || lag != nil && *lag >= LagWarningSeconds:
		status = Warning
	case !r.LagVisible || !r.SlotsVisible || !r.SendersVisible:
		status = Unavailable // the text reads "none", but the role may not see
	}
	return newFinding("replication.status", status, strings.Join(lines, "\n"), map[string]any{
		"is_replica": r.Replica, "lag_seconds": r.Lag, "active_slots": len(r.Slots) - inactive, "inactive_slots": inactive,
		"lag_visible": r.LagVisible, "slots_visible": r.SlotsVisible, "senders_visible": r.SendersVisible,
		"lag_warning_seconds": LagWarningSeconds, "lag_critical_seconds": lagCriticalSeconds, "lag_confirmed_seconds": r.Confirmed,
	}, items, false)
}

// IndexHitRate and TableHitRate report the cache hit rate; rate is nil without statistics.
func IndexHitRate(rate *float64) Finding { return hitRate("buffer.index_hit_rate", "Index", rate) }

func TableHitRate(rate *float64) Finding { return hitRate("buffer.table_hit_rate", "Table", rate) }

func hitRate(check, noun string, rate *float64) Finding {
	threshold := hitRateThreshold * 100
	if rate == nil {
		return newFinding(check, Unavailable, fmt.Sprintf("No %s cache statistics available.", strings.ToLower(noun)),
			map[string]any{"hit_rate_percent": nil, "threshold_percent": threshold}, nil, false)
	}
	percent := *rate * 100
	status, side := OK, "above"
	if percent < threshold {
		status, side = Warning, "below"
	}
	return newFinding(check, status, fmt.Sprintf("%s cache hit rate: %.1f%% (%s %.1f%% threshold)", noun, percent, side, threshold),
		map[string]any{"hit_rate_percent": percent, "threshold_percent": threshold}, nil, false)
}

// LockPair is a session waiting for another. Wait is nil when the wait start is unknown.
type LockPair struct {
	Waiting, Blocking int64
	Wait              *float64
}

// Locks reports blocked sessions from up to MaxLockPairs+1 pairs: the extra one only tells there are more.
func Locks(pairs []LockPair) Finding {
	if len(pairs) == 0 {
		return newFinding("locks.blocking", OK, "No blocking sessions found.", map[string]any{"count": 0}, nil, false)
	}
	more := len(pairs) > MaxLockPairs
	pairs = pairs[:min(len(pairs), MaxLockPairs)]
	lines := make([]string, 0, len(pairs)+1)
	items := make([]map[string]any, 0, len(pairs))
	for _, p := range pairs {
		wait := "wait duration unavailable"
		if p.Wait != nil {
			wait = fmt.Sprintf("wait %.1fs", *p.Wait)
		}
		lines = append(lines, fmt.Sprintf("Waiting PID %d blocked by PID %d (%s)", p.Waiting, p.Blocking, wait))
		items = append(items, map[string]any{"waiting_pid": p.Waiting, "blocking_pid": p.Blocking, "wait_seconds": p.Wait})
	}
	count := any(len(pairs))
	if more {
		lines = append(lines, "Additional blocking pairs omitted.")
		count = nil // the real total is unknown
	}
	return newFinding("locks.blocking", Warning, strings.Join(lines, "\n"), map[string]any{"count": count}, items, more)
}

// Constraint is a constraint that is not validated. The referenced fields are set for a foreign key.
type Constraint struct {
	Name, Schema, Table               string
	ReferencedSchema, ReferencedTable *string
}

// InvalidConstraints reports the constraints that are not validated.
func InvalidConstraints(constraints []Constraint) Finding {
	if len(constraints) == 0 {
		return newFinding("constraint.invalid", OK, "No invalid constraints found.", map[string]any{"count": 0}, nil, false)
	}
	var lines []string
	items := make([]map[string]any, 0, len(constraints))
	for _, c := range constraints {
		if c.ReferencedTable != nil && *c.ReferencedTable != "" {
			lines = append(lines, fmt.Sprintf("Constraint '%s' on table '%s.%s' referencing '%s.%s' is invalid",
				c.Name, c.Schema, c.Table, python(c.ReferencedSchema), *c.ReferencedTable))
		} else {
			lines = append(lines, fmt.Sprintf("Constraint '%s' on table '%s.%s' is invalid", c.Name, c.Schema, c.Table))
		}
		items = append(items, map[string]any{
			"name": c.Name, "schema": c.Schema, "table": c.Table, "referenced_schema": c.ReferencedSchema, "referenced_table": c.ReferencedTable,
		})
	}
	lines = append([]string{"Invalid constraints found:"}, listed(lines, "constraints")...)
	return newFinding("constraint.invalid", Warning, strings.Join(lines, "\n"), map[string]any{"count": len(constraints)}, items, false)
}

// Transaction is a client session of the database with a transaction open, or one the role cannot inspect.
type Transaction struct {
	PID                       int64
	State, User, Application  *string
	XactSeconds, StateSeconds *float64
	Hidden                    bool // the role lacks pg_read_all_stats to see it
}

// LongTransactions reports the transactions open for too long.
func LongTransactions(sessions []Transaction) Finding {
	hidden, idle := 0, 0
	var long []Transaction
	var oldest *float64
	for _, s := range sessions {
		if s.Hidden {
			hidden++
			continue
		}
		if s.State != nil && strings.HasPrefix(*s.State, "idle in transaction") {
			idle++
		}
		if s.XactSeconds == nil {
			continue
		}
		if oldest == nil || *s.XactSeconds > *oldest {
			oldest = s.XactSeconds
		}
		if *s.XactSeconds >= longWarningSeconds {
			long = append(long, s)
		}
	}
	var lines []string
	items := make([]map[string]any, 0, min(len(long), maxSessions))
	if len(long) > 0 {
		lines = append(lines, "Long-running transactions found:")
		for _, s := range long[:min(len(long), maxSessions)] {
			lines = append(lines, fmt.Sprintf("PID %d (%s, user %s) has had a transaction open for %.0fs", s.PID, python(s.State), python(s.User), *s.XactSeconds))
			items = append(items, map[string]any{
				"pid": s.PID, "state": s.State, "xact_seconds": s.XactSeconds, "state_seconds": s.StateSeconds,
				"usename": s.User, "application_name": s.Application,
			})
		}
		if len(long) > maxSessions {
			lines = append(lines, "Additional transactions omitted.")
		}
	}
	if hidden > 0 {
		plural := "s"
		if hidden == 1 {
			plural = ""
		}
		lines = append(lines, fmt.Sprintf("%d session%s could not be inspected (the role lacks pg_read_all_stats).", hidden, plural))
	}
	status := OK
	switch {
	case oldest != nil && *oldest >= longCriticalSeconds:
		status = Critical
	case len(long) > 0:
		status = Warning
	case hidden > 0:
		status = Unavailable
	}
	summary := strings.Join(lines, "\n")
	if summary == "" {
		summary = "No long-running transactions found."
	}
	return newFinding("transactions.long_running", status, summary, map[string]any{
		"count": len(long), "oldest_seconds": oldest, "idle_in_transaction": idle, "hidden_sessions": hidden,
		"warning_seconds": longWarningSeconds, "critical_seconds": longCriticalSeconds,
	}, items, len(long) > maxSessions)
}

// PreparedTransaction is a prepared transaction; XminAge is the age of its own xid.
type PreparedTransaction struct {
	ID, Database string
	XminAge      int64
	AgeSeconds   float64
}

// XminSlot is a replication slot that holds back xmin.
type XminSlot struct {
	Name     string
	Database *string
	Active   bool
	XminAge  int64
}

// XminHolders reports what holds back the xmin horizon besides sessions. unreadable names the view the role
// may not read, if any.
func XminHolders(prepared []PreparedTransaction, slots []XminSlot, unreadable string) Finding {
	if unreadable != "" {
		return newFinding("transactions.xmin_holders", Unavailable, unreadable+" could not be read by this role.", nil, nil, false)
	}
	var lines []string
	items := make([]map[string]any, 0, len(prepared)+len(slots))
	suspicious := false
	var oldest *int64
	older := func(age int64) {
		if oldest == nil || age > *oldest {
			oldest = &age
		}
	}
	for _, p := range prepared {
		items = append(items, map[string]any{"kind": "prepared", "name": p.ID, "database": p.Database, "xmin_age": p.XminAge, "active": nil, "age_seconds": p.AgeSeconds})
		lines = append(lines, fmt.Sprintf("Prepared transaction '%s' (database: %s) has been open for %.0fs, xmin age %s", p.ID, p.Database, p.AgeSeconds, thousands(p.XminAge)))
		suspicious = suspicious || p.AgeSeconds >= preparedWarningSeconds
		older(p.XminAge)
	}
	for _, s := range slots {
		items = append(items, map[string]any{"kind": "slot", "name": s.Name, "database": s.Database, "xmin_age": s.XminAge, "active": s.Active, "age_seconds": nil})
		state := "inactive"
		if s.Active {
			state = "active"
		}
		lines = append(lines, fmt.Sprintf("Replication slot '%s' (database: %s, %s) holds xmin age %s", s.Name, python(s.Database), state, thousands(s.XminAge)))
		suspicious = suspicious || !s.Active
		older(s.XminAge)
	}
	status, summary := OK, strings.Join(listed(lines, "holders"), "\n")
	if suspicious {
		status = Warning
	}
	if summary == "" {
		summary = "No prepared transactions or replication slots are holding back xmin."
	}
	return newFinding("transactions.xmin_holders", status, summary,
		map[string]any{"prepared_count": len(prepared), "slot_count": len(slots), "oldest_xmin_age": oldest}, items, false)
}

// DeadTable is a table with at least MinDeadTuples dead tuples and MinDeadPercent of its rows dead.
type DeadTable struct {
	Schema, Table string
	Dead, Live    int64
	DeadPercent   float64
	SinceVacuum   *float64 // nil when never vacuumed
}

// DeadTuples reports the tables with many dead tuples; readable is false when the role may not read the statistics.
func DeadTuples(tables []DeadTable, readable bool) Finding {
	metrics := map[string]any{"count": 0, "min_dead_tuples": int64(MinDeadTuples), "min_dead_percent": MinDeadPercent}
	switch {
	case !readable:
		return newFinding("bloat.dead_tuples", Unavailable, "pg_stat_user_tables could not be read by this role.", metrics, nil, false)
	case len(tables) == 0:
		return newFinding("bloat.dead_tuples", OK, "No tables with significant dead tuples found.", metrics, nil, false)
	}
	lines := []string{"Tables with many dead tuples:"}
	items := make([]map[string]any, 0, len(tables))
	for i, t := range tables {
		if i < maxTextTables {
			vacuumed := "never vacuumed"
			if t.SinceVacuum != nil {
				vacuumed = fmt.Sprintf("last vacuumed %.0fs ago", *t.SinceVacuum)
			}
			lines = append(lines, fmt.Sprintf("Table '%s.%s' has %s dead tuples (%.1f%% of rows), %s", t.Schema, t.Table, thousands(t.Dead), t.DeadPercent, vacuumed))
		}
		items = append(items, map[string]any{
			"schema": t.Schema, "table": t.Table, "dead_tuples": t.Dead, "live_tuples": t.Live, "dead_percent": t.DeadPercent,
			"seconds_since_vacuum": t.SinceVacuum,
		})
	}
	if len(tables) > maxTextTables {
		lines = append(lines, fmt.Sprintf("%d more tables omitted.", len(tables)-maxTextTables))
	}
	lines = append(lines, "Counts are statistics estimates, not page measurements.")
	metrics["count"] = len(tables)
	return newFinding("bloat.dead_tuples", Warning, strings.Join(lines, "\n"), metrics, items, false)
}

// Activity holds the counters of pg_stat_database for the current database.
type Activity struct {
	Deadlocks, TempFiles, TempBytes, Commits, Rollbacks, Conflicts int64
	ChecksumFailures                                               *int64 // nil when data checksums are off
	StatsReset                                                     *time.Time
	SinceReset                                                     *float64
}

// DatabaseActivity reports the counters of the database; a is nil when they could not be read.
func DatabaseActivity(a *Activity) Finding {
	if a == nil {
		return newFinding("database.activity", Unavailable, "pg_stat_database could not be read for this database.", nil, nil, false)
	}
	transactions := a.Commits + a.Rollbacks
	var rollbackPercent *float64
	rollbacks := "no transactions recorded"
	if transactions != 0 {
		rollbackPercent = new(100 * float64(a.Rollbacks) / float64(transactions))
		rollbacks = fmt.Sprintf("%.1f%% of %s transactions rolled back", *rollbackPercent, thousands(transactions))
	}
	reset, since := isoformat(a.StatsReset), "created (never reset)"
	if reset != nil {
		since = "last reset (" + *reset + ")"
	}
	failures := a.ChecksumFailures != nil && *a.ChecksumFailures != 0
	summary := fmt.Sprintf("%d deadlocks, %d temp files (%d bytes), %s since statistics were %s.", a.Deadlocks, a.TempFiles, a.TempBytes, rollbacks, since)
	status := OK
	switch {
	case failures:
		status = Critical
		summary = fmt.Sprintf("Data checksum failures detected: %d. ", *a.ChecksumFailures) + summary
	case a.Deadlocks != 0:
		status = Warning
	}
	// The rollback rate never changes the status: restricted mode itself ends every query with ROLLBACK.
	return newFinding("database.activity", status, summary, map[string]any{
		"deadlocks": a.Deadlocks, "temp_files": a.TempFiles, "temp_bytes": a.TempBytes, "xact_commit": a.Commits, "xact_rollback": a.Rollbacks,
		"rollback_percent": rollbackPercent, "conflicts": a.Conflicts, "checksum_failures": a.ChecksumFailures, "stats_reset": reset,
		"seconds_since_reset": a.SinceReset,
	}, nil, false)
}

// CheckpointStats holds the checkpoint counters of the instance.
type CheckpointStats struct {
	Timed, Requested int64
	StatsReset       *time.Time
	SinceReset       *float64
}

// Checkpoints reports how often checkpoints are forced by WAL volume; c is nil when the counters could not be read.
func Checkpoints(c *CheckpointStats) Finding {
	if c == nil {
		return newFinding("checkpoint.pressure", Unavailable, "Checkpoint statistics could not be read by this role.", nil, nil, false)
	}
	total := c.Timed + c.Requested
	var percent *float64
	share := ""
	if total != 0 {
		percent = new(100 * float64(c.Requested) / float64(total))
		share = fmt.Sprintf(" (%.1f%% requested)", *percent)
	}
	reset := isoformat(c.StatsReset)
	since := "statistics were created (never reset)"
	if reset != nil {
		since = *reset
	}
	high := percent != nil && total >= minCheckpoints && *percent >= requestedWarnPercent
	summary := fmt.Sprintf("Checkpoints: %d timed, %d requested%s since %s.", c.Timed, c.Requested, share, since)
	status := OK
	if high {
		status = Warning
		summary += " Checkpoints are often forced by WAL volume; consider raising max_wal_size."
	}
	return newFinding("checkpoint.pressure", status, summary, map[string]any{
		"timed": c.Timed, "requested": c.Requested, "requested_percent": percent, "stats_reset": reset, "seconds_since_reset": c.SinceReset,
		"min_checkpoints": int64(minCheckpoints), "requested_warning_percent": requestedWarnPercent,
	}, nil, false)
}

// listed keeps the first MaxItems lines of rows, like the items, and tells how many it left out: a summary of
// every row could push the report over the response limit.
func listed(lines []string, noun string) []string {
	if len(lines) <= MaxItems {
		return lines
	}
	return append(lines[:MaxItems:MaxItems], fmt.Sprintf("%d more %s omitted.", len(lines)-MaxItems, noun))
}

// thousands writes n with comma separators, as Python's "{:,}" does.
func thousands(n int64) string {
	digits := strconv.FormatInt(n, 10)
	sign := ""
	if n < 0 {
		sign, digits = "-", digits[1:]
	}
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return sign + digits
}

// python writes an optional text as Python's f-strings do, with None for nil.
func python(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

// isoformat writes t as Python's datetime.isoformat does, in UTC.
func isoformat(t *time.Time) *string {
	if t == nil {
		return nil
	}
	layout := "2006-01-02T15:04:05-07:00"
	if t.Nanosecond()/1000 != 0 {
		layout = "2006-01-02T15:04:05.000000-07:00"
	}
	return new(t.UTC().Format(layout))
}
