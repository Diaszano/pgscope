//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

const healthSetup = `
CREATE TABLE review_items (id bigint GENERATED ALWAYS AS IDENTITY (MAXVALUE 10000) PRIMARY KEY, a int, b int, note text);
INSERT INTO review_items (id) OVERRIDING SYSTEM VALUE SELECT generate_series(1, 5);
SELECT setval(pg_get_serial_sequence('review_items', 'id'), 9900);
CREATE INDEX review_a ON review_items (a);
CREATE INDEX review_ab ON review_items (a, b);
CREATE INDEX review_broken ON review_items (note);
UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'review_broken'::regclass;
CREATE TABLE churned (id int, note text) WITH (autovacuum_enabled = false);
INSERT INTO churned SELECT g, 'x' FROM generate_series(1, 20000) g;
DELETE FROM churned;
GRANT SELECT ON review_items, review_items_id_seq TO ` + mcpRole

// healthOf checks the health of a new database made with setup.
func healthOf(t *testing.T, setup string) (*app.Health, string) {
	t.Helper()
	s := startPostgres(t)
	db := newDatabase(t, s, setup)
	return app.NewHealth(newPools(t, s, db), postgres.Health{}, 1<<20), db
}

// analyze returns the findings of one call by check.
func analyze(t *testing.T, h *app.Health, spec string) map[string]health.Finding {
	t.Helper()
	got, err := h.Analyze(t.Context(), nil, spec, func(health.Report) int { return 0 })
	report := only(t, got, err)
	byCheck := map[string]health.Finding{}
	for _, f := range report.Findings {
		byCheck[f.Check] = f
	}
	return byCheck
}

// eventually calls analyze until ok accepts the finding of check, for statistics that arrive late: an idle
// backend sends them after up to 10 s.
func eventually(t *testing.T, h *app.Health, spec, check string, ok func(health.Finding) bool) health.Finding {
	t.Helper()
	var f health.Finding
	for range 300 {
		if f = analyze(t, h, spec)[check]; ok(f) {
			return f
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: %+v", check, f)
	return f
}

func TestHealthRunsEveryCheck(t *testing.T) {
	h, db := healthOf(t, healthSetup)
	got, err := h.Analyze(t.Context(), nil, "all", func(health.Report) int { return 0 })
	report := only(t, got, err)
	var checks []string
	for _, f := range report.Findings {
		checks = append(checks, f.Check)
		// A new database may have no buffer statistics yet.
		if f.Status == health.Unavailable && !strings.HasPrefix(f.Check, "buffer.") {
			t.Errorf("%s: %s", f.Check, f.Summary)
		}
	}
	want := []string{
		"index.invalid", "index.duplicate", "index.bloat", "index.unused", "connection.usage", "vacuum.wraparound", "sequence.capacity",
		"replication.status", "buffer.index_hit_rate", "buffer.table_hit_rate", "locks.blocking", "constraint.invalid",
		"transactions.long_running", "transactions.xmin_holders", "bloat.dead_tuples", "database.activity", "checkpoint.pressure",
	}
	if report.Database != db || !slices.Equal(checks, want) {
		t.Errorf("%s: %v", report.Database, checks)
	}
	byCheck := analyze(t, h, "index, sequence, checkpoint")
	if f := byCheck["index.invalid"]; f.Status != health.Warning || f.Summary != "Invalid indexes found: review_broken on review_items is invalid." {
		t.Errorf("%+v", f)
	}
	if f := byCheck["index.duplicate"]; f.Status != health.Warning || len(f.Items) != 1 || f.Items[0]["index"] != "review_a" || f.Items[0]["covered_by"] != "review_ab" {
		t.Errorf("%+v", f)
	}
	if f := byCheck["sequence.capacity"]; f.Status != health.Warning || !strings.Contains(f.Summary, "100 advances remaining") {
		t.Errorf("%+v", f)
	}
	// pg_stat_checkpointer from 17 on, pg_stat_bgwriter before.
	if f := byCheck["checkpoint.pressure"]; f.Status == health.Unavailable || f.Metrics["timed"] == nil {
		t.Errorf("%+v", f)
	}
}

func TestHealthReportsDeadTuples(t *testing.T) {
	h, _ := healthOf(t, healthSetup)
	f := eventually(t, h, "bloat", "bloat.dead_tuples", func(f health.Finding) bool { return f.Status == health.Warning })
	i := slices.IndexFunc(f.Items, func(item map[string]any) bool { return item["table"] == "churned" })
	if i < 0 || f.Items[i]["dead_tuples"] != int64(20000) || f.Items[i]["dead_percent"] != 100.0 {
		t.Errorf("%+v", f.Items)
	}
}

func TestHealthReportsBlockedSessionsAndOpenTransactions(t *testing.T) {
	h, db := healthOf(t, healthSetup)
	s := startPostgres(t)
	first, second := adminConn(t, s, db), adminConn(t, s, db)
	execute(t, first, "BEGIN; UPDATE review_items SET note = note WHERE id = 5")
	waiting := make(chan error, 1)
	go func() {
		_, err := second.Exec(context.Background(), "UPDATE review_items SET note = note WHERE id = 5")
		waiting <- err
	}()
	locks := eventually(t, h, "locks", "locks.blocking", func(f health.Finding) bool { return f.Status == health.Warning })
	if !strings.Contains(locks.Summary, "blocked by PID") || locks.Items[0]["wait_seconds"] == nil {
		t.Errorf("%+v", locks)
	}
	// Shorter than the threshold of 300 s, but the session is seen.
	open := analyze(t, h, "transactions")["transactions.long_running"]
	if open.Metrics["oldest_seconds"] == nil || open.Metrics["hidden_sessions"] != int64(0) {
		t.Errorf("%+v", open)
	}
	execute(t, first, "ROLLBACK")
	if err := <-waiting; err != nil {
		t.Error(err)
	}
}

func TestHealthViewWithoutPrivilegeIsUnavailableAlone(t *testing.T) {
	h, _ := healthOf(t, "REVOKE SELECT ON pg_catalog.pg_stat_user_tables FROM PUBLIC")
	byCheck := analyze(t, h, "constraint, bloat, database")
	for check, status := range map[string]health.Status{"constraint.invalid": health.OK, "bloat.dead_tuples": health.Unavailable, "database.activity": health.OK} {
		if byCheck[check].Status != status {
			t.Errorf("%s: %+v", check, byCheck[check])
		}
	}
}

func TestHealthTool(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "")
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	a := call(t, session, readyLimit, "analyze_db_health", map[string]any{"health_type": "connection, locks"})
	assertSummary(t, a, db+"=ok")
	var report struct {
		Database string
		Status   string
		Findings []struct {
			Check, Scope string
			Metrics      map[string]any
			Items        []any
		}
	}
	if err := json.Unmarshal(a.Results[0].Data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Database != db || len(report.Findings) != 2 || report.Findings[0].Check != "connection.usage" || report.Findings[0].Scope != "instance" ||
		report.Findings[1].Items == nil || report.Findings[0].Metrics["clients"] == nil {
		t.Errorf("%s", a.Results[0].Data)
	}
	a = call(t, session, readyLimit, "analyze_db_health", map[string]any{"health_type": "nope"})
	if !a.IsError {
		t.Error("isError is false")
	}
}

// TestHealthMeasuresTimesWhenTheCheckRuns runs the checks in a session older than what they measure: with the
// start of the transaction as the time now, waits and ages would come out negative.
func TestHealthMeasuresTimesWhenTheCheckRuns(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, healthSetup)
	first, second, admin := adminConn(t, s, db), adminConn(t, s, db), adminConn(t, s, db)
	_, err := app.Across(t.Context(), newPools(t, s, db), nil, app.SessionOptions{ReadOnly: true}, func(ctx context.Context, session app.Session) (any, error) {
		if _, err := session.Query(ctx, "SELECT 1"); err != nil { // the transaction has begun
			return nil, err
		}
		time.Sleep(1500 * time.Millisecond)
		execute(t, first, "BEGIN; UPDATE review_items SET note = note WHERE id = 5")
		waiting := make(chan error, 1)
		go func() {
			_, err := second.Exec(ctx, "UPDATE review_items SET note = note WHERE id = 5")
			waiting <- err
		}()
		defer func() {
			execute(t, first, "ROLLBACK")
			if err := <-waiting; err != nil {
				t.Error(err)
			}
		}()
		var pairs int64
		for pairs == 0 {
			if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE NOT granted").Scan(&pairs); err != nil {
				return nil, err
			}
		}
		checks := map[string]health.Finding{}
		for _, healthType := range []string{"locks", "transactions"} {
			found, err := postgres.Health{}.Check(ctx, session, healthType)
			if err != nil {
				return nil, err
			}
			for _, f := range found {
				checks[f.Check] = f
			}
		}
		if wait := checks["locks.blocking"].Items[0]["wait_seconds"]; wait == nil || wait.(float64) < 0 {
			t.Errorf("wait %v", wait)
		}
		if oldest := checks["transactions.long_running"].Metrics["oldest_seconds"]; oldest == nil || oldest.(float64) < 0 {
			t.Errorf("oldest %v", oldest)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
