package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goaler/internal/mcp"
	"goaler/internal/web/views"
)

func (h *handler) routesMCP(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/authorize", h.oauthAuthorizePage)
	mux.HandleFunc("POST /oauth/authorize", h.oauthAuthorizeSubmit)

	mux.HandleFunc("POST /settings/mcp/toggle", h.mcpToggle)
	mux.HandleFunc("POST /settings/mcp/grants/{id}/revoke", h.mcpRevokeGrant)
	mux.HandleFunc("POST /settings/mcp/pats", h.mcpCreatePAT)
	mux.HandleFunc("POST /settings/mcp/pats/{id}/revoke", h.mcpRevokePAT)
}

func (h *handler) allowRedirectOriginCSP(w http.ResponseWriter, redirectURI string) {
	if origin := mcp.RedirectOrigin(redirectURI); origin != "" {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy+" "+origin)
	}
}

func (h *handler) oauthAuthorizePage(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	ar, errMsg := h.mcp.ValidateAuthorize(r)
	if errMsg != "" {
		w.WriteHeader(http.StatusBadRequest)
		render(w, r, views.OAuthConsentPage(views.OAuthConsentData{
			Username: u.Username,
			Error:    errMsg,
		}))
		return
	}

	enabled, err := h.s.MCPEnabled(u.ID)
	if err != nil {
		fail(w, r, err)
		return
	}
	if !enabled {
		w.WriteHeader(http.StatusForbidden)
		render(w, r, views.OAuthConsentPage(views.OAuthConsentData{
			Username:    u.Username,
			ClientName:  ar.Client.ClientName,
			MCPDisabled: true,
		}))
		return
	}

	h.allowRedirectOriginCSP(w, ar.RedirectURI)
	render(w, r, views.OAuthConsentPage(views.OAuthConsentData{
		Username:       u.Username,
		ClientID:       ar.Client.ClientID,
		ClientName:     ar.Client.ClientName,
		RedirectURI:    ar.RedirectURI,
		RedirectOrigin: mcp.RedirectOrigin(ar.RedirectURI),
		CodeChallenge:  ar.CodeChallenge,
		State:          ar.State,
		Resource:       ar.Resource,
		RequestedScope: ar.Requested,
		CanWrite:       mcp.HasScope(ar.Requested, mcp.ScopeWrite),
	}))
}

func (h *handler) oauthAuthorizeSubmit(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	ar, errMsg := h.mcp.ValidateAuthorize(r)
	if errMsg != "" {
		w.WriteHeader(http.StatusBadRequest)
		render(w, r, views.OAuthConsentPage(views.OAuthConsentData{
			Username: u.Username,
			Error:    errMsg,
		}))
		return
	}

	h.allowRedirectOriginCSP(w, ar.RedirectURI)

	if strings.TrimSpace(r.FormValue("decision")) != "allow" {
		target := mcp.BuildCallbackURL(ar.RedirectURI, map[string]string{
			"error":             "access_denied",
			"error_description": "The user denied the authorization request.",
			"state":             ar.State,
		})
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	// Never grant write access if the client only requested read.
	granted := mcp.ScopeRead
	if mcp.HasScope(ar.Requested, mcp.ScopeWrite) {
		granted = mcp.ParseScopeSelection(r.FormValue("scope"))
	}

	rawCode, err := h.mcp.IssueAuthCode(u.ID, currentDEK(r), ar.Client, ar.RedirectURI, ar.CodeChallenge, ar.Resource, granted)
	if errors.Is(err, mcp.ErrMCPDisabled) {
		w.WriteHeader(http.StatusForbidden)
		render(w, r, views.OAuthConsentPage(views.OAuthConsentData{
			Username:    u.Username,
			ClientName:  ar.Client.ClientName,
			MCPDisabled: true,
		}))
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}

	target := mcp.BuildCallbackURL(ar.RedirectURI, map[string]string{
		"code":  rawCode,
		"state": ar.State,
	})
	http.Redirect(w, r, target, http.StatusFound)
}

func (h *handler) mcpToggle(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	enable := strings.TrimSpace(r.FormValue("enabled")) == "1"
	if err := h.s.SetMCPEnabled(u.ID, enable); err != nil {
		fail(w, r, err)
		return
	}
	notice := "MCP & AI agent access disabled. All connected apps and tokens were revoked."
	if enable {
		notice = "MCP & AI agent access enabled."
	}
	h.renderSettings(w, r, u, notice, "")
}

func (h *handler) mcpRevokeGrant(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := h.s.RevokeOAuthGrant(u.ID, id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderSettings(w, r, u, "Connected app revoked.", "")
}

func (h *handler) mcpCreatePAT(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	name := strings.TrimSpace(r.FormValue("name"))
	scope := mcp.ParseScopeSelection(r.FormValue("scope"))
	var ttl time.Duration
	switch strings.TrimSpace(r.FormValue("expiry")) {
	case "30d":
		ttl = 30 * 24 * time.Hour
	case "90d":
		ttl = 90 * 24 * time.Hour
	case "365d":
		ttl = 365 * 24 * time.Hour
	case "never", "":
		ttl = 0
	default:
		ttl = 90 * 24 * time.Hour
	}

	rawToken, pat, err := h.mcp.CreatePAT(u.ID, currentDEK(r), name, scope, ttl)
	if errors.Is(err, mcp.ErrMCPDisabled) {
		w.WriteHeader(http.StatusForbidden)
		h.renderSettings(w, r, u, "", "Enable MCP & AI agents before creating a token.")
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		h.renderSettings(w, r, u, "", err.Error())
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	render(w, r, views.PATCreatedPage(views.PATCreatedData{
		Name:   pat.Name,
		Scope:  mcp.ScopeLabel(pat.Scope),
		Token:  rawToken,
		MCPURL: h.mcp.MCPURL(r),
	}))
}

func (h *handler) mcpRevokePAT(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := h.s.DeleteMCPPAT(u.ID, id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderSettings(w, r, u, "Personal access token revoked.", "")
}
