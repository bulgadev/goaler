package mcp

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"goaler/internal/store"
	"goaler/internal/vault"
)

type ctxKey int

const principalCtxKey ctxKey = iota + 1

type principal struct {
	User  *store.User
	DEK   []byte
	Scope string
}

func currentPrincipal(ctx context.Context) *principal {
	p, _ := ctx.Value(principalCtxKey).(*principal)
	return p
}

func (svc *Service) buildMCPHandler() http.Handler {
	readOnlySrv := svc.newMCPServer(false)
	readWriteSrv := svc.newMCPServer(true)

	return sdkmcp.NewStreamableHTTPHandler(func(r *http.Request) *sdkmcp.Server {
		p := currentPrincipal(r.Context())
		if p != nil && HasScope(p.Scope, ScopeWrite) {
			return readWriteSrv
		}
		return readOnlySrv
	}, &sdkmcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: svc.trustProxy,
		MaxRequestBodyBytes:        2 << 20,
	})
}

func (svc *Service) newMCPServer(allowWrite bool) *sdkmcp.Server {
	s := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "goaler",
		Version: "1.0.0",
	}, &sdkmcp.ServerOptions{
		Instructions: "Goaler personal goals, sticky notes, and rich-text docs (represented as Markdown). Use get_today for daily overview, list_docs and get_doc for long-form docs, search to find items across goals, notes, and docs, and get_image to see images in notes and docs.",
	})
	svc.registerReadTools(s)
	if allowWrite {
		svc.registerWriteTools(s)
	}
	return s
}

func (svc *Service) handleMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if ok, wait := svc.mcpLimit.allow(svc.clientIP(r)); !ok {
		writeRateLimit(w, wait)
		return
	}

	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok = strings.TrimSpace(tok)
	if !ok || tok == "" {
		svc.writeMCPUnauthorized(w, r)
		return
	}

	u, dek, scope, err := svc.AuthenticateBearer(tok)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("mcp auth error: %v", err)
		}
		svc.writeMCPUnauthorized(w, r)
		return
	}
	defer vault.Zero(dek)

	ctx := context.WithValue(r.Context(), principalCtxKey, &principal{
		User:  u,
		DEK:   dek,
		Scope: scope,
	})
	svc.mcpHandler.ServeHTTP(w, r.WithContext(ctx))
}

func (svc *Service) writeMCPUnauthorized(w http.ResponseWriter, r *http.Request) {
	metaURL := svc.BaseURL(r) + "/.well-known/oauth-protected-resource"
	w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+metaURL+`", scope="read write"`)
	writeJSON(w, http.StatusUnauthorized, map[string]string{
		"error":             "unauthorized",
		"error_description": "Valid Bearer token required.",
	})
}

func (svc *Service) userStore(ctx context.Context) (*store.UserStore, *principal, error) {
	p := currentPrincipal(ctx)
	if p == nil || p.User == nil {
		return nil, nil, errors.New("unauthenticated request")
	}
	return svc.s.ForUser(p.User.ID, p.User.Timezone, p.DEK), p, nil
}

func (svc *Service) writeStore(ctx context.Context) (*store.UserStore, error) {
	us, p, err := svc.userStore(ctx)
	if err != nil {
		return nil, err
	}
	if !HasScope(p.Scope, ScopeWrite) {
		return nil, errors.New("insufficient scope: write access is required")
	}
	return us, nil
}
