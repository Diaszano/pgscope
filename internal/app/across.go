package app

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// Outcome is the result of one database.
type Outcome[T any] struct {
	Database   string // the resolved name; empty when the URI does not name the database
	Authorized bool   // whether the name was accepted when the call began; any other name may be a secret
	Data       T      // the zero value when Err is not nil
	Err        error
}

// Across runs fn in one session per database, at most MaxPools at a time, and returns the outcomes in
// the order of databases, without repeats. No database means the default one. The error of one database
// does not stop the others. It returns an error only when ctx ends, and only after every fn returned.
// A database that starts late is authorized again, so one revoked during the call is refused.
func Across[T any](ctx context.Context, p *Pools, databases []string, o SessionOptions, fn func(context.Context, Session) (T, error)) ([]Outcome[T], error) {
	return across(ctx, p, databases, func(ctx context.Context, c *call, name string) (data T, err error) {
		err = p.withSession(ctx, c, name, o, func(ctx context.Context, s Session) (err error) {
			data, err = fn(ctx, s)
			return err
		})
		return data, err
	})
}

// across is Across with run in place of the session: run gets the call to share and the resolved name.
func across[T any](ctx context.Context, p *Pools, databases []string, run func(context.Context, *call, string) (T, error)) ([]Outcome[T], error) {
	if len(databases) == 0 {
		databases = []string{""}
	}
	names, _, errs := p.dir.AuthorizeAll(ctx, databases)
	outcomes := make([]Outcome[T], 0, len(names)) // never grows: the goroutines keep pointers to its items
	seen := make(map[string]bool, len(names))
	c := &call{}
	var g errgroup.Group // without its context: one error must not cancel the others
	g.SetLimit(p.cfg.MaxPools)
	for i, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		outcomes = append(outcomes, Outcome[T]{Database: name, Authorized: errs[i] == nil, Err: errs[i]})
		if errs[i] != nil {
			continue
		}
		out := &outcomes[len(outcomes)-1]
		g.Go(func() error {
			out.Data, out.Err = runIn(ctx, c, name, run)
			return nil
		})
	}
	_ = g.Wait() // each outcome has its own error
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return outcomes, nil
}

// panicError is a panic of a database call. Its text has only the type of the value, which may carry secrets.
type panicError struct{ value any }

func (e panicError) Error() string { return fmt.Sprintf("panic in database call: %T", e.value) }

// Unwrap returns the value when it is an error, so that a log can name the type of its cause.
// It hides a fault.Error, which would make the panic a public error.
func (e panicError) Unwrap() error {
	err, _ := e.value.(error)
	if _, ok := errors.AsType[*fault.Error](err); ok {
		return nil
	}
	return err
}

// runIn runs one database. A panic becomes a panicError.
func runIn[T any](ctx context.Context, c *call, name string, run func(context.Context, *call, string) (T, error)) (data T, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = panicError{v}
		}
		if err != nil {
			data = *new(T)
		}
	}()
	return run(ctx, c, name)
}
