package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func errSQL(message string) *fault.Error { return fault.New("SQL_ERROR", message, false) }

var errUnreadable = errSQL("The result has a value that cannot be read.")

// connectError is the public error of a failure to connect: the context error of the caller, or a fixed one.
func connectError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return app.ErrDatabaseUnavailable()
}

// publicError replaces an error of the driver, whose text may carry secrets or SQL. The session deadline
// has app.ErrQueryTimeout as its cause, which tells it from the end of the caller's context.
func publicError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		if timeout, ok := errors.AsType[*fault.Error](context.Cause(ctx)); ok {
			return timeout
		}
		return ctx.Err()
	}
	failure, ok := errors.AsType[*pgconn.PgError](err)
	switch {
	case !ok:
		return app.ErrDatabaseUnavailable()
	case failure.Code == "57014": // query_canceled, which statement_timeout also gives
		return app.ErrQueryTimeout()
	case failure.Code == "08P01": // protocol_violation, for example a $1 without its argument
	case slices.ContainsFunc([]string{"08", "28", "40", "53", "55", "57", "58"}, func(class string) bool { return strings.HasPrefix(failure.Code, class) }):
		return app.ErrDatabaseUnavailable()
	}
	return rejected(failure.Code)
}

// rejected is the public error of a statement the database refused with sqlstate.
func rejected(sqlstate string) *fault.Error {
	f := errSQL(fmt.Sprintf("The database rejected the statement (SQLSTATE %s).", sqlstate))
	f.SQLState = sqlstate
	return f
}

// logFailure says why a connection failed without the text of the driver, which may carry secrets.
func logFailure(logger *slog.Logger, err error, attrs ...any) {
	state := ""
	if failure, ok := errors.AsType[*pgconn.PgError](err); ok {
		state = failure.Code
	}
	logger.Warn("database connection failed", append(attrs, "reason", failureReason(err, state), "sqlstate", state)...)
}

func failureReason(err error, sqlstate string) string {
	_, isDNS := errors.AsType[*net.DNSError](err)
	network, isNetwork := errors.AsType[net.Error](err)
	text := err.Error()
	switch {
	case strings.HasPrefix(sqlstate, "28"):
		return "auth"
	case sqlstate != "":
		return "server"
	case isDNS:
		return "dns"
	case errors.Is(err, context.DeadlineExceeded), isNetwork && network.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case strings.Contains(text, "tls: "), strings.Contains(text, "tls error: "): // most of these have no type
		return "tls"
	case isNetwork, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "network"
	}
	return "other"
}
