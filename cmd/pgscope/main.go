// Command pgscope is a PostgreSQL MCP server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/adapters/config"
	"github.com/Diaszano/pgscope/internal/adapters/mcpserver"
	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	exitOK      = 0
	exitRuntime = 1
	exitConfig  = 2

	// shutdownGrace is how long pending requests may take to finish after a signal.
	shutdownGrace     = time.Second
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
)

// version is set at build time with -ldflags "-X main.version=...".
var version = ""

func resolveVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "unknown"
}

// signalError is the reason the context of run ends.
type signalError struct{ syscall.Signal }

func (e signalError) Error() string { return e.String() }
func (e signalError) exitCode() int { return 128 + int(e.Signal) }

func main() {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		first := signalError{(<-signals).(syscall.Signal)}
		cancel(first) // before the log, which blocks if nobody reads stderr
		newLogger(os.Stderr).Info("shutting down", "signal", first.String())
		os.Exit(signalError{(<-signals).(syscall.Signal)}.exitCode())
	}()

	code := run(ctx, os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout, os.Stderr)
	if s, ok := errors.AsType[signalError](context.Cause(ctx)); ok && code == exitOK {
		code = s.exitCode()
	}
	os.Exit(code)
}

func newLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

// run is the whole program except for signals, which the caller turns into the end of ctx.
// It returns the exit code, which is 0 when ctx ends.
func run(ctx context.Context, args []string, getenv func(string) (string, bool), stdin io.ReadCloser, stdout io.WriteCloser, stderr io.Writer) int {
	refuse := func(reason string) int {
		_, _ = fmt.Fprintln(stderr, "pgscope:", reason)
		return exitConfig
	}
	cfg, err := config.Parse(args, getenv, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		return refuse(err.Error())
	case cfg.ShowVersion:
		_, _ = fmt.Fprintln(stdout, resolveVersion())
		return exitOK
	}
	conn, err := postgres.ParseURI(cfg.DatabaseURI)
	if err != nil {
		return refuse(err.Error())
	}
	dirCfg, err := directoryConfig(cfg, postgres.DatabaseName(conn))
	if err != nil {
		return refuse(err.Error())
	}

	logger := newLogger(stderr)
	stdio := cfg.Transport == "stdio"
	if !stdio && !cfg.Query.Enabled {
		logger.Warn("Query guardrails are disabled for remote transport; SQL execution is unbounded.")
	}
	// With discovery the mode is unrestricted only when --access-mode asks for it.
	if cfg.AutoDiscover && cfg.AccessMode == "unrestricted" {
		logger.Warn("Multi-database discovery is enabled with --access-mode=unrestricted: tools can write to every " +
			"authorized database. Prefer restricted mode and least-privilege PostgreSQL roles.")
	}
	logger.Info("starting pgscope", "version", resolveVersion(), "access_mode", cfg.AccessMode, "transport", cfg.Transport)

	startup, stopStartup := context.WithCancel(ctx)
	defer stopStartup()
	if stdio {
		stdin = pumpStdin(ctx, stdin, stopStartup)
	}

	directory := app.NewDirectory(dirCfg, postgres.NewDiscovery(conn), time.Now)
	if cfg.AutoDiscover {
		_, err := directory.List(startup, false)
		failure, isFault := errors.AsType[*fault.Error](err)
		switch {
		case err == nil:
		case !isFault: // interrupted by a signal or by the end of stdin
			return exitOK
		case failure.Code == "DATABASE_NOT_ALLOWED":
			return refuse(failure.Message)
		default:
			logger.Warn("Database discovery is unavailable at startup; starting degraded")
		}
	}

	server := mcpserver.New(resolveVersion(), directory, logger)
	if stdio {
		return serveStdio(ctx, server, stdin, stdout, logger)
	}
	handler := mcpserver.Handler(server, mcpserver.HTTPOptions{
		Token: cfg.HTTPAuth.Token, Hosts: cfg.HTTPAuth.Hosts, Origins: cfg.HTTPAuth.Origins,
	}, logger)
	return serveHTTP(ctx, net.JoinHostPort(cfg.HTTPHost, strconv.Itoa(cfg.HTTPPort)), handler, logger)
}

// directoryConfig decides the default database and checks it against the filters.
func directoryConfig(c config.Config, uriDatabase string) (app.DirectoryConfig, error) {
	d := app.DirectoryConfig{
		AutoDiscover: c.AutoDiscover,
		Default:      uriDatabase,
		Filter:       database.Filter{Allowed: c.Allowed, Excluded: c.Excluded},
		TTL:          c.DiscoveryTTL,
	}
	if !c.AutoDiscover {
		return d, nil // only the database of the URI is reachable, whatever the other settings say
	}
	if c.DefaultDatabase != "" {
		d.Default = c.DefaultDatabase
	}
	switch {
	case d.Default == "":
		return d, errors.New("DATABASE_DEFAULT_DATABASE or an explicit dbname in DATABASE_URI is required when DATABASE_AUTO_DISCOVER=true")
	case slices.Contains(c.Excluded, d.Default):
		return d, fmt.Errorf("Default database '%s' is excluded by DATABASE_EXCLUDED_DATABASES", d.Default) //nolint:staticcheck // the message of the Python version
	case len(c.Allowed) > 0 && !slices.Contains(c.Allowed, d.Default):
		return d, fmt.Errorf("Default database '%s' is not in DATABASE_ALLOWED_DATABASES", d.Default) //nolint:staticcheck // the message of the Python version
	}
	return d, nil
}

// pumpStdin reads stdin from the start, so that its end calls ended even while nothing consumes
// the data yet. The returned reader also ends with ctx, which cancels the pending requests:
// a read of the real stdin cannot be interrupted.
func pumpStdin(ctx context.Context, stdin io.Reader, ended func()) io.ReadCloser {
	chunks := make(chan []byte, 16) // enough for what a client sends before the first answer
	go func() {
		defer ended()
		defer close(chunks)
		for {
			chunk := make([]byte, 32*1024)
			n, err := stdin.Read(chunk)
			if n > 0 {
				chunks <- chunk[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	reader, writer := io.Pipe()
	context.AfterFunc(ctx, func() { _ = writer.Close() })
	go func() {
		defer func() { _ = writer.Close() }()
		for chunk := range chunks {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
		}
	}()
	return reader
}

func serveStdio(ctx context.Context, server *mcp.Server, stdin io.ReadCloser, stdout io.WriteCloser, logger *slog.Logger) int {
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, &mcp.IOTransport{Reader: stdin, Writer: stdout}) }()
	select {
	case err := <-done:
		// A client that dies in the middle of a message closed stdin too.
		if err != nil && ctx.Err() == nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			logger.Error("the stdio session failed: invalid input or stdout closed")
			return exitRuntime
		}
	case <-ctx.Done():
		select {
		case <-done: //nolint:errcheck // the process is ending anyway
		case <-time.After(shutdownGrace):
		}
	}
	return exitOK
}

func serveHTTP(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger) int {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return exitOK
		}
		reason := "the address cannot be used"
		if errno, ok := errors.AsType[syscall.Errno](err); ok {
			reason = errno.Error()
		}
		logger.Error("cannot listen for HTTP", "address", addr, "reason", reason)
		return exitRuntime
	}
	// No WriteTimeout: it would cut long queries.
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          httpErrorLog(logger),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	logger.Info("listening for HTTP", "address", listener.Addr().String())
	select {
	case <-done:
		logger.Error("the HTTP server stopped", "address", addr)
		return exitRuntime
	case <-ctx.Done():
	}
	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	if server.Shutdown(grace) != nil {
		_ = server.Close()
	}
	return exitOK
}

// httpErrorLog drops the text of net/http, which can hold panic values and client data.
func httpErrorLog(logger *slog.Logger) *log.Logger { return log.New(fixedError{logger}, "", 0) }

type fixedError struct{ logger *slog.Logger }

func (f fixedError) Write(p []byte) (int, error) {
	f.logger.Error("HTTP server error")
	return len(p), nil
}
