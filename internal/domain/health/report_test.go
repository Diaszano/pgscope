package health

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func TestTypes(t *testing.T) {
	all := []string{
		"index", "connection", "vacuum", "sequence", "replication", "buffer", "locks", "constraint", "transactions", "bloat", "database", "checkpoint",
	}
	for _, c := range []struct {
		spec string
		want []string
	}{
		{"index", []string{"index"}},
		{" vacuum ,index, index", []string{"index", "vacuum"}},
		{"constraint,locks", []string{"locks", "constraint"}},
		{"all", all},
		{"index, all", all},
	} {
		if got, err := Types(c.spec); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("Types(%q) = %v, %v; want %v", c.spec, got, err, c.want)
		}
	}
	for _, spec := range []string{"", "index,", "nope", "INDEX", "index, s3cret"} {
		_, err := Types(spec)
		f, ok := errors.AsType[*fault.Error](err)
		if !ok || f.Code != "INVALID_HEALTH_TYPE" || f.Retryable || f.Message != "Invalid health types provided. Valid values are: "+
			"all, bloat, buffer, checkpoint, connection, constraint, database, index, locks, replication, sequence, transactions, vacuum. "+
			"Please try again with a comma-separated list of valid health types." {
			t.Errorf("Types(%q): %v", spec, err)
		}
	}
}

func TestNewFindingFillsTypeAndScope(t *testing.T) {
	f := newFinding("connection.usage", OK, "s", nil, nil, false)
	if f.HealthType != "connection" || f.Scope != "instance" || f.Metrics == nil || f.Items == nil {
		t.Errorf("%+v", f)
	}
	if f := newFinding("index.bloat", OK, "s", nil, nil, false); f.Scope != "database" {
		t.Errorf("%+v", f)
	}
}

func TestItemsAreCappedAndCountStaysReal(t *testing.T) {
	items := make([]map[string]any, 250)
	for i := range items {
		items[i] = map[string]any{"index": "i"}
	}
	f := newFinding("index.unused", Warning, "long text", map[string]any{"count": 250}, items, false)
	if len(f.Items) != MaxItems || !f.Truncated || f.Metrics["count"] != int64(250) || f.Summary != "long text" {
		t.Errorf("%d items, %+v", len(f.Items), f.Metrics)
	}
}

func TestValuesBecomeJSONScalars(t *testing.T) {
	n, s := int64(3), "x"
	f := newFinding("buffer.index_hit_rate", OK, "s", map[string]any{
		"a": math.Inf(1), "b": math.NaN(), "c": new(math.Inf(-1)), "d": (*float64)(nil), "e": 1, "f": &n, "g": &s, "h": (*string)(nil), "i": 99.5,
	}, nil, false)
	want := map[string]any{"a": nil, "b": nil, "c": nil, "d": nil, "e": int64(1), "f": int64(3), "g": "x", "h": nil, "i": 99.5}
	if !reflect.DeepEqual(f.Metrics, want) {
		t.Errorf("got %#v", f.Metrics)
	}
}

func TestUnknownCheckOrValueTypePanics(t *testing.T) {
	for _, fn := range []func(){
		func() { newFinding("nope.nope", OK, "s", nil, nil, false) },
		func() { newFinding("locks.blocking", OK, "s", nil, []map[string]any{{"wait": []int{3}}}, false) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			fn()
		}()
	}
}

func TestReportStatusIsTheWorstFinding(t *testing.T) {
	unavailable := newFinding("buffer.index_hit_rate", Unavailable, "a", nil, nil, false)
	warning := newFinding("locks.blocking", Warning, "b", nil, nil, false)
	critical := newFinding("vacuum.wraparound", Critical, "c", nil, nil, false)
	ok := newFinding("index.invalid", OK, "c", nil, nil, false)
	for _, c := range []struct {
		findings []Finding
		want     Status
	}{
		{[]Finding{unavailable, warning, ok}, Warning},
		{[]Finding{ok, unavailable}, Unavailable},
		{[]Finding{ok}, OK},
		{nil, OK},
		{[]Finding{warning, critical, unavailable}, Critical},
	} {
		if r := NewReport("db", c.findings); r.Status != c.want || r.Database != "db" {
			t.Errorf("%+v, want %s", r, c.want)
		}
	}
}
