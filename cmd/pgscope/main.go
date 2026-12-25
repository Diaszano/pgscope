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
	"math"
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
	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/query"
)

const (
	exitOK      = 0
	exitRuntime = 1
	exitConfig  = 2

	// shutdownGrace is how long pending requests may take to finish after a signal.
	shutdownGrace = time.Second
	// poolsCloseLimit is how long sessions in progress may take to end once the transport is closed.
	poolsCloseLimit = 300 * time.Millisecond
	// shutdownLimit ends the process whatever run is doing. It leaves shutdownGrace time to work.
	shutdownLimit     = shutdownGrace + 500*time.Millisecond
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
	// A client that closes stderr or stdout must not kill the process: the write fails instead.
	signal.Ignore(syscall.SIGPIPE)
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		first := signalError{(<-signals).(syscall.Signal)}
		cancel(first)
		// Apart, because it blocks if nobody reads stderr.
		go newLogger(os.Stderr).Info("shutting down", "signal", first.String())
		select {
		case second := <-signals:
			os.Exit(signalError{second.(syscall.Signal)}.exitCode())
		case <-time.After(shutdownLimit): // run is stuck, for example in a log nobody reads
			os.Exit(first.exitCode())
		}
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
	logger := newLogger(stderr)
	if cfg.DockerRemapLocalhost {
		host := dockerHost(ctx)
		if uri := config.RemapLocalhost(cfg.DatabaseURI, host); uri != cfg.DatabaseURI {
			cfg.DatabaseURI = uri
			logger.Info("DATABASE_DOCKER_REMAP_LOCALHOST: localhost in the database URI now points at the Docker host", "host", host)
		}
	}
	conn, err := postgres.ParseURI(cfg.DatabaseURI)
	if err != nil {
		return refuse(err.Error())
	}
	dirCfg, err := directoryConfig(cfg, postgres.DatabaseName(conn))
	if err != nil {
		return refuse(err.Error())
	}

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

	directory := app.NewDirectory(dirCfg, postgres.NewDiscovery(conn, logger), time.Now)
	if cfg.AutoDiscover {
		_, err := directory.List(ctx, false)
		failure, isFault := errors.AsType[*fault.Error](err)
		switch {
		case err == nil:
		case !isFault: // interrupted by a signal
			return exitOK
		case failure.Code == "DATABASE_NOT_ALLOWED":
			return refuse(failure.Message)
		default:
			logger.Warn("Database discovery is unavailable at startup; starting degraded")
		}
	}

	opts := postgres.PoolOptions{
		MaxConns: int32(min(cfg.PoolMaxSize, math.MaxInt32)), //nolint:gosec // clamped
		Idle:     cfg.PoolIdle,
	}
	pools := app.NewPools(app.PoolsConfig{MaxPools: cfg.MaxPools, Idle: cfg.PoolIdle}, directory,
		postgres.NewConnector(conn, opts, logger), time.Now)
	defer func() {
		// Within shutdownLimit: shutdownGrace for the transport, then this.
		ctx, cancel := context.WithTimeout(context.Background(), poolsCloseLimit)
		defer cancel()
		pools.Close(ctx)
	}()

	restricted := cfg.AccessMode == "restricted"
	executor := app.NewExecutor(pools, app.ExecutorConfig{
		Restricted: restricted,
		Budget: query.Budget{
			Enabled:     cfg.Query.Enabled,
			DefaultRows: cfg.Query.DefaultMaxRows, HardRows: cfg.Query.HardMaxRows,
			DefaultTimeout: cfg.Query.DefaultTimeout, HardTimeout: cfg.Query.HardTimeout,
		},
		MaxResultBytes: cfg.Query.MaxResultBytes,
		MaxConcurrency: cfg.Query.MaxConcurrency,
		Pagination: app.PaginationConfig{
			Enabled:         cfg.Pagination.Enabled,
			DefaultPageSize: cfg.Pagination.DefaultPageSize, MaxPageSize: cfg.Pagination.MaxPageSize,
			CursorTTL: cfg.Pagination.CursorTTL, MaxCursors: cfg.Pagination.MaxActiveCursors,
		},
	}, sqlparse.Inspect, sqlparse.CheckScript, sqlparse.Paginator{}, sqlparse.Binder{}, postgres.Indexes{})
	server := mcpserver.New(resolveVersion(), pools, app.NewCatalog(pools, postgres.Catalog{}, cfg.Query.MaxResultBytes),
		app.NewHealth(pools, postgres.Health{}, cfg.Query.MaxResultBytes), executor,
		app.NewWorkload(pools, postgres.Workload{}, cfg.Query.MaxResultBytes), executor, restricted, cfg.IncludeTrace,
		mcpserver.Confirmation{Destructive: sqlparse.Destructive, Required: cfg.Query.ConfirmDestructive == "required"}, logger)
	if stdio {
		return serveStdio(ctx, server, stdin, stdout, logger)
	}
	handler := mcpserver.Handler(server, mcpserver.HTTPOptions{
		Token: cfg.HTTPAuth.Token, Hosts: cfg.HTTPAuth.Hosts, Origins: cfg.HTTPAuth.Origins,
	}, logger)
	return serveHTTP(ctx, cfg.HTTPHost, cfg.HTTPPort, handler, logger)
}

// lookupHost resolves a host name; tests replace it.
var lookupHost = net.DefaultResolver.LookupHost

// dockerHost is host.docker.internal when that name resolves within a second, and otherwise the
// usual address of the Docker bridge. Neither is checked to answer.
func dockerHost(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := lookupHost(ctx, "host.docker.internal"); err == nil {
		return "host.docker.internal"
	}
	return "172.17.0.1"
}

// directoryConfig decides the default database and checks it against the filters.
// Its errors do not repeat the name: it may be a connection string pasted by mistake.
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
		return d, errors.New("The default database is excluded by DATABASE_EXCLUDED_DATABASES") //nolint:staticcheck // shown to the operator as a sentence
	case len(c.Allowed) > 0 && !slices.Contains(c.Allowed, d.Default):
		return d, errors.New("The default database is not in DATABASE_ALLOWED_DATABASES") //nolint:staticcheck // shown to the operator as a sentence
	}
	return d, nil
}

func serveStdio(ctx context.Context, server *mcp.Server, stdin io.Reader, stdout io.Writer, logger *slog.Logger) int {
	transport := mcpserver.NewStdio(stdin, stdout, logger)
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, transport) }()
	var err error
	select {
	case err = <-done:
	case <-transport.Stuck():
		err = errors.New("the client does not read stdout")
	case <-ctx.Done():
		select {
		case <-done: //nolint:errcheck // the process is ending anyway
		case <-time.After(shutdownGrace):
		}
	}
	if err != nil && ctx.Err() == nil {
		logger.Error("the stdio session failed: stdout cannot be written")
		return exitRuntime
	}
	return exitOK
}

// listen opens every loopback address localhost resolves to, as clients may try any of them, or
// the one address of any other host. It skips the addresses this machine does not have, but a
// busy one is an error: the program that holds it would get requests, and tokens, meant for us.
func listen(ctx context.Context, host string, port int) (listeners []net.Listener, err error) {
	hosts := []string{host}
	if host == "localhost" {
		if hosts, err = net.DefaultResolver.LookupHost(ctx, host); err != nil {
			return nil, err
		}
		hosts = slices.DeleteFunc(hosts, func(a string) bool { return !net.ParseIP(a).IsLoopback() })
		slices.Sort(hosts)
		hosts = slices.Compact(hosts)
	}
	missing := errors.New("no loopback address")
	for _, h := range hosts {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(h, strconv.Itoa(port)))
		switch {
		case err == nil:
			listeners = append(listeners, l)
		case addressMissing(err):
			missing = err
		default:
			for _, open := range listeners {
				_ = open.Close()
			}
			return nil, err
		}
	}
	if len(listeners) == 0 {
		return nil, missing
	}
	return listeners, nil
}

// addressMissing reports whether a listen failed because the machine does not have the address.
func addressMissing(err error) bool {
	errno, _ := errors.AsType[syscall.Errno](err)
	switch errno {
	case syscall.EADDRNOTAVAIL, syscall.EAFNOSUPPORT,
		10049, 10047: // the same two on Windows, whose syscall constants are not the values it returns
		return true
	}
	return false
}

func serveHTTP(ctx context.Context, host string, port int, handler http.Handler, logger *slog.Logger) int {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	listeners, err := listen(ctx, host, port)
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
	stopped := make(chan struct{}, len(listeners))
	for _, l := range listeners {
		go func() {
			_ = server.Serve(l)
			stopped <- struct{}{}
		}()
		logger.Info("listening for HTTP", "address", l.Addr().String())
	}
	select {
	case <-stopped:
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
