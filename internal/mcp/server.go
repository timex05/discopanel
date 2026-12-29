package mcp

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/discohaus/discopanel/internal/auth"
	"github.com/discohaus/discopanel/internal/rbac"
	"github.com/discohaus/discopanel/pkg/config"
	"github.com/discohaus/discopanel/pkg/logger"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server wraps the stateless Streamable HTTP MCP handler with DiscoPanel auth and origin checks.
type Server struct {
	catalog        *Catalog
	invoker        Invoker
	authManager    *auth.Manager
	enforcer       *rbac.Enforcer
	readOnly       bool
	trustedEdge    bool
	allowedOrigins map[string]bool
	log            *logger.Logger
	handler        http.Handler
}

// NewHandler creates the HTTP handler for the built-in /mcp Streamable HTTP endpoint.
func NewHandler(rpcMux http.Handler, authManager *auth.Manager, enforcer *rbac.Enforcer, cfg *config.MCPConfig, trustedEdge bool, log *logger.Logger) (http.Handler, error) {
	catalog, err := NewCatalog()
	if err != nil {
		return nil, fmt.Errorf("failed to build MCP API catalog: %w", err)
	}

	allowedOrigins := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, origin := range cfg.AllowedOrigins {
		if norm, ok := canonicalOrigin(origin); ok {
			allowedOrigins[norm] = true
		}
	}

	s := &Server{
		catalog:        catalog,
		invoker:        NewHTTPInvoker(rpcMux, catalog),
		authManager:    authManager,
		enforcer:       enforcer,
		readOnly:       cfg.ReadOnly,
		trustedEdge:    trustedEdge,
		allowedOrigins: allowedOrigins,
		log:            log,
	}

	// DisableLocalhostProtection is required because DiscoPanel's internal proxy (httpLane)
	// forwards external requests to the panel backend over 127.0.0.1 with the external Host header.
	// Origin validation below protects against cross-origin and browser DNS-rebinding attacks.
	s.handler = sdkmcp.NewStreamableHTTPHandler(s.serverForRequest, &sdkmcp.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: true,
	})

	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.isOriginAllowed(r) {
		if s.log != nil {
			s.log.Warn("MCP: rejected disallowed origin %q for host %q", r.Header.Get("Origin"), r.Host)
		}
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}

	authHeader := r.Header.Get("Authorization")
	user, err := s.authManager.AuthenticateFromHeader(r.Context(), authHeader)
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx := withCaller(r.Context(), Caller{
		User:         user,
		AuthHeader:   authHeader,
		RemoteAddr:   r.RemoteAddr,
		SourcePrefix: "mcp",
	})
	s.handler.ServeHTTP(w, r.WithContext(ctx))
}

func (s *Server) serverForRequest(r *http.Request) *sdkmcp.Server {
	caller, ok := callerFromContext(r.Context())
	if !ok {
		return nil
	}

	version := config.AppVersion()
	if version == "" {
		version = "dev"
	}

	mcpServer := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "discopanel",
		Version: version,
	}, &sdkmcp.ServerOptions{
		Instructions: "DiscoPanel Minecraft server management MCP server. Use curated tools for common server, console, file, property, mod, task, module, diagnostic, and proxy tasks. For any other DiscoPanel API endpoint (including users, roles, invites, auth settings, API tokens, proxy listeners, module templates, support bundles, and uploads), use api_list_operations, api_describe_operation, and api_call_read/api_call_write/api_call_destructive.",
	})

	caps := CapabilitySet{
		Read:    true,
		Write:   !s.readOnly,
		Execute: !s.readOnly,
	}
	registerCuratedTools(mcpServer, s.catalog, s.invoker, s.enforcer, caller.User, caps)
	registerDocTools(mcpServer)
	registerAPITools(mcpServer, s.catalog, s.invoker, s.enforcer, caller.User, caps)
	registerResources(mcpServer, s.catalog, s.invoker, s.enforcer, caller.User)
	return mcpServer
}

func (s *Server) isOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	normOrigin, ok := canonicalOrigin(origin)
	if !ok {
		return false
	}
	if s.allowedOrigins[normOrigin] {
		return true
	}
	expected := requestOrigin(r, s.trustedEdge)
	return expected != "" && normOrigin == expected
}

func requestOrigin(r *http.Request, trustedEdge bool) string {
	host := strings.TrimSpace(r.Host)
	if trustedEdge {
		if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" {
			if first, _, _ := strings.Cut(fh, ","); strings.TrimSpace(first) != "" {
				host = strings.TrimSpace(first)
			}
		}
	}
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if fp := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); fp == "https" || fp == "http" {
		// DiscoPanel's internal httpLane always sets X-Forwarded-Proto for proxied requests.
		scheme = fp
	}
	norm, ok := canonicalOrigin(scheme + "://" + host)
	if !ok {
		return ""
	}
	return norm
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(u.Host)
	if scheme == "http" {
		host = strings.TrimSuffix(host, ":80")
	} else if scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host, true
}
