package mcpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const tokenScope = "pgscope"

// HTTPOptions is the access policy of the HTTP transport. An empty Token means no
// authentication: the server must then listen on loopback only, and Hosts and Origins are ignored.
type HTTPOptions struct {
	Token          string
	Hosts, Origins []string
}

// Handler serves s at /mcp. With a token, a request is refused in this order, whatever
// its path and method: 401 for the token, 421 for the Host, 403 for the Origin.
// Without one, a Host or an Origin that is not loopback is refused with 403.
func Handler(s *mcp.Server, o HTTPOptions, logger *slog.Logger) http.Handler {
	authenticated := o.Token != ""
	mux := http.NewServeMux()
	// No Logger here either, for the reason given in New.
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		PropagateRequestCancellation: true,
		// The list of hosts replaces this protection, and a proxy on the same machine would trip it.
		DisableLocalhostProtection: authenticated,
	}))
	if !authenticated {
		return checkHost(checkOrigin(mux, isLoopbackOrigin, logger), isLoopbackHost, http.StatusForbidden, logger)
	}
	return auth.RequireBearerToken(verifier(o.Token), &auth.RequireBearerTokenOptions{
		Scopes:                 []string{tokenScope},
		AllowMissingExpiration: true, // the configured token does not expire
	})(checkHost(checkOrigin(mux, listed(o.Origins), logger), listed(o.Hosts), http.StatusMisdirectedRequest, logger))
}

func verifier(token string) auth.TokenVerifier {
	want := sha256.Sum256([]byte(token)) // equal sizes, so the comparison does not reveal the length
	return func(_ context.Context, got string, _ *http.Request) (*auth.TokenInfo, error) {
		sum := sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(sum[:], want[:]) != 1 {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{Scopes: []string{tokenScope}, UserID: "configured-http-client"}, nil
	}
}

// listed compares without case, as hosts and schemes are defined, but does not add default ports.
func listed(values []string) func(string) bool {
	return func(got string) bool {
		return slices.ContainsFunc(values, func(v string) bool { return strings.EqualFold(v, got) })
	}
}

func checkHost(next http.Handler, allowed func(string) bool, status int, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r.Host) {
			refuse(w, logger, status, "Host not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkOrigin lets a request without Origin pass: only browsers send it.
func checkOrigin(next http.Handler, allowed func(string) bool, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, origin := range r.Header.Values("Origin") {
			if !allowed(origin) {
				refuse(w, logger, http.StatusForbidden, "Origin not allowed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// refuse logs the fixed reason only: the refused value comes from the client.
func refuse(w http.ResponseWriter, logger *slog.Logger, status int, reason string) {
	logger.Warn("http request refused", "status", status, "reason", reason)
	http.Error(w, reason, status)
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && isLoopback(u.Hostname())
}

func isLoopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil { // no port
		host = strings.Trim(hostport, "[]")
	}
	return isLoopback(host)
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
