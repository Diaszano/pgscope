// Package health evaluates the health checks of a database and builds its report.
package health

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// Status is the result of a check. The constants are in order of severity.
type Status string

const (
	OK          Status = "ok"
	Unavailable Status = "unavailable"
	Warning     Status = "warning"
	Critical    Status = "critical"
)

// MaxItems is the number of items a finding keeps; the rest only set Truncated.
const MaxItems = 100

// Finding is the result of one check.
type Finding struct {
	Check, HealthType, Scope string // "index.invalid", "index", "database" or "instance"
	Status                   Status
	Summary                  string
	Metrics                  map[string]any   // only int64, finite float64, string, bool or nil
	Items                    []map[string]any // at most MaxItems
	Truncated                bool
}

// Report is the health of one database.
type Report struct {
	Database string
	Status   Status // the most severe of the findings
	Findings []Finding
}

// scopes maps each check to its scope; the health type is the part before the dot.
var scopes = map[string]string{
	"index.invalid":             "database",
	"index.duplicate":           "database",
	"index.bloat":               "database",
	"index.unused":              "database",
	"connection.usage":          "instance",
	"vacuum.wraparound":         "database",
	"sequence.capacity":         "database",
	"replication.status":        "instance",
	"buffer.index_hit_rate":     "database",
	"buffer.table_hit_rate":     "database",
	"locks.blocking":            "database",
	"constraint.invalid":        "database",
	"transactions.long_running": "database",
	"transactions.xmin_holders": "instance",
	"bloat.dead_tuples":         "database",
	"database.activity":         "database",
	"checkpoint.pressure":       "instance",
}

// types are the health types in the order the checks run.
var types = []string{
	"index", "connection", "vacuum", "sequence", "replication", "buffer", "locks", "constraint", "transactions", "bloat", "database",
	"checkpoint",
}

// Types reads a comma-separated list of health types, such as "index, buffer" or "all", and returns them
// without repeats, in the order the checks run.
func Types(spec string) ([]string, error) {
	asked := map[string]bool{}
	for t := range strings.SplitSeq(spec, ",") {
		t = strings.TrimSpace(t)
		if t != "all" && !slices.Contains(types, t) {
			valid := append([]string{"all"}, types...)
			slices.Sort(valid)
			return nil, fault.New("INVALID_HEALTH_TYPE", "Invalid health types provided. Valid values are: "+strings.Join(valid, ", ")+
				". Please try again with a comma-separated list of valid health types.", false)
		}
		asked[t] = true
	}
	var out []string
	for _, t := range types {
		if asked[t] || asked["all"] {
			out = append(out, t)
		}
	}
	return out, nil
}

// NewReport returns the report of a database, whose status is the most severe of the findings.
func NewReport(database string, findings []Finding) Report {
	severity := []Status{OK, Unavailable, Warning, Critical}
	status := OK
	for _, f := range findings {
		if slices.Index(severity, f.Status) > slices.Index(severity, status) {
			status = f.Status
		}
	}
	return Report{Database: database, Status: status, Findings: findings}
}

// newFinding fills the health type and scope from check, keeps at most MaxItems items and makes every value a
// JSON scalar. It panics on an unknown check or value type: both are mistakes of this package.
func newFinding(check string, status Status, summary string, metrics map[string]any, items []map[string]any, truncated bool) Finding {
	scope, ok := scopes[check]
	if !ok {
		panic("unknown health check " + check)
	}
	f := Finding{
		Check: check, HealthType: strings.SplitN(check, ".", 2)[0], Scope: scope, Status: status, Summary: summary,
		Metrics: scalars(metrics), Items: make([]map[string]any, 0, min(len(items), MaxItems)),
		Truncated: truncated || len(items) > MaxItems,
	}
	for _, item := range items[:min(len(items), MaxItems)] {
		f.Items = append(f.Items, scalars(item))
	}
	return f
}

func scalars(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = scalar(k, v)
	}
	return out
}

// scalar turns v into int64, finite float64, string, bool or nil. Pointers stand for nullable values.
func scalar(key string, v any) any {
	switch v := v.(type) {
	case nil, int64, string, bool:
		return v
	case int:
		return int64(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return v
	case *int64:
		return deref(v)
	case *float64:
		if v == nil {
			return nil
		}
		return scalar(key, *v)
	case *string:
		return deref(v)
	case *bool:
		return deref(v)
	}
	panic(fmt.Sprintf("health value %q has type %T", key, v))
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
