package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

func TestDeniedIsOnlyThePublicErrorOfInsufficientPrivilege(t *testing.T) {
	ctx := context.Background()
	if !denied(publicError(ctx, &pgconn.PgError{Code: "42501", Message: "permission denied"})) {
		t.Error("42501 is not denied")
	}
	for _, err := range []error{
		nil, rejected("42P01"), errors.New("SQL_ERROR: The database rejected the statement (SQLSTATE 42501)."),
		fault.New("OTHER", "The database rejected the statement (SQLSTATE 42501).", false), &pgconn.PgError{Code: "42501"},
	} {
		if denied(err) {
			t.Errorf("%v is denied", err)
		}
	}
}

// replicaSession answers the replication queries of a streaming replica whose lag is lags[0], then lags[1].
type replicaSession struct {
	app.Session
	lags  []float64
	reads *int
}

func (s replicaSession) Query(_ context.Context, sql string, _ ...any) (app.Result, error) {
	switch {
	case sql == lagSQL:
		*s.reads++
		return app.Result{Rows: [][]any{{s.lags[min(*s.reads, len(s.lags))-1]}}}, nil
	case strings.Contains(sql, "pg_replication_slots"):
		return app.Result{}, nil
	case strings.Contains(sql, "pg_stat_wal_receiver"):
		return app.Result{Rows: [][]any{{"streaming"}}}, nil
	}
	return app.Result{Rows: [][]any{{true}}}, nil // pg_is_in_recovery and the senders
}

func (replicaSession) Savepoint(_ context.Context, fn func() error) error { return fn() }

func TestReplicationRechecksAHighLag(t *testing.T) {
	reads := 0
	f, err := Health{Recheck: time.Nanosecond}.replication(t.Context(), replicaSession{lags: []float64{700, 90}, reads: &reads})
	if err != nil || reads != 2 || f.Status != health.Warning || f.Metrics["lag_confirmed_seconds"] != 90.0 {
		t.Errorf("%d reads, %+v, %v", reads, f, err)
	}
}

func TestReplicationRecheckWaitEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	reads := 0
	_, err := Health{Recheck: time.Hour}.replication(ctx, replicaSession{lags: []float64{700}, reads: &reads})
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Errorf("%d reads, %v", reads, err)
	}
}

func TestRowReadsTypedAndNullValues(t *testing.T) {
	now := time.Now()
	r := &row{values: []any{"a", int64(2), nil, now, 1.5}}
	if get[string](r, 0) != "a" || get[int64](r, 1) != 2 || nullable[int64](r, 2) != nil || *nullable[time.Time](r, 3) != now || *nullable[float64](r, 4) != 1.5 ||
		r.err != nil {
		t.Fatalf("%+v", r)
	}
	for _, read := range []func(*row){
		func(r *row) { get[string](r, 1) },
		func(r *row) { get[int64](r, 5) },
		func(r *row) { nullable[int32](r, 1) },
	} {
		r := &row{values: r.values}
		if read(r); !errors.Is(r.err, errUnreadable) {
			t.Errorf("err = %v", r.err)
		}
	}
}
