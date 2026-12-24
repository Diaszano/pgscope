package mcpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"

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
		return checkOrigin(mux, isLoopbackOrigin, logger)
	}
	listed := func(origin string) bool { return slices.Contains(o.Origins, origin) }
	return auth.RequireBearerToken(verifier(o.Token), &auth.RequireBearerTokenOptions{
		Scopes:                 []string{tokenScope},
		AllowMissingExpiration: true, // the configured token does not expire
	})(checkHost(checkOrigin(mux, listed, logger), o.Hosts, logger))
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

func checkHost(next http.Handler, hosts []string, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(hosts, r.Host) {
			refuse(w, logger, http.StatusMisdirectedRequest, "Host not allowed")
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
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(u.Hostname())
	return err == nil && addr.IsLoopback()
}
