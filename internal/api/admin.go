package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/keystore"
	"github.com/revanth0109/llm-gateway/internal/oidc"
)

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// keyInput accepts key fields plus an optional plain text value. The value is
// hashed before it reaches the key store.
type keyInput struct {
	keystore.Key
	Value string `json:"value,omitempty"`
}

// keyOutput returns key metadata and, only at creation or value change, the
// plain text value once.
type keyOutput struct {
	keystore.Key
	Value string `json:"value,omitempty"`
}

// isAdmin accepts the admin key or an OIDC session of an admin user.
func (a *API) isAdmin(r *http.Request) bool {
	if a.cfg.Admin.Key != "" {
		tok := strings.TrimSpace(bearerToken(r))
		tok = strings.TrimPrefix(tok, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(a.cfg.Admin.Key)) == 1 {
			return true
		}
	}
	if id, ok := a.session(r); ok && id.Admin {
		return true
	}
	return false
}

func (a *API) session(r *http.Request) (oidc.Identity, bool) {
	if a.oidc == nil {
		return oidc.Identity{}, false
	}
	c, err := r.Cookie(oidc.SessionCookie)
	if err != nil {
		return oidc.Identity{}, false
	}
	return a.oidc.VerifySession(c.Value)
}

func (a *API) adminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.isAdmin(r) {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "admin key or admin session required")
			return
		}
		next(w, r)
	}
}

func (a *API) adminListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.keys.ListKeys(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, map[string]any{"object": "list", "data": keys})
}

func (a *API) adminGetKey(w http.ResponseWriter, r *http.Request) {
	keys, err := a.keys.ListKeys(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	for _, k := range keys {
		if k.Name == r.PathValue("name") {
			writeJSON(w, k)
			return
		}
	}
	writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "key not found")
}

func (a *API) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	var in keyInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	k := in.Key
	if k.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "name is required")
		return
	}
	value := in.Value
	if value == "" {
		value = "sk-gw-" + randomToken(16)
	}
	k.ValueHash = keystore.HashValue(value)
	if k.Team != "" {
		if _, ok, err := a.keys.GetTeam(r.Context(), k.Team); err != nil || !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "team "+k.Team+" does not exist")
			return
		}
	}
	if err := a.keys.PutKey(r.Context(), k); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSONStatus(w, http.StatusCreated, keyOutput{Key: k, Value: value})
}

func (a *API) adminUpdateKey(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	old, found := a.findKey(r, name)
	var in keyInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	k := in.Key
	k.Name = name
	k.ValueHash = ""
	if in.Value != "" {
		k.ValueHash = keystore.HashValue(in.Value)
	} else if found {
		k.ValueHash = old.ValueHash
	}
	if k.ValueHash == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "value is required")
		return
	}
	if k.Team != "" {
		if _, ok, err := a.keys.GetTeam(r.Context(), k.Team); err != nil || !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "team "+k.Team+" does not exist")
			return
		}
	}
	if err := a.keys.PutKey(r.Context(), k); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, keyOutput{Key: k, Value: in.Value})
}

func (a *API) findKey(r *http.Request, name string) (keystore.Key, bool) {
	keys, err := a.keys.ListKeys(r.Context())
	if err != nil {
		return keystore.Key{}, false
	}
	for _, k := range keys {
		if k.Name == name {
			return k, true
		}
	}
	return keystore.Key{}, false
}

func (a *API) adminDeleteKey(w http.ResponseWriter, r *http.Request) {
	if err := a.keys.DeleteKey(r.Context(), r.PathValue("name")); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, map[string]any{"deleted": true})
}

func (a *API) adminListTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := a.keys.ListTeams(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, map[string]any{"object": "list", "data": teams})
}

func (a *API) adminGetTeam(w http.ResponseWriter, r *http.Request) {
	t, ok, err := a.keys.GetTeam(r.Context(), r.PathValue("name"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "team not found")
		return
	}
	writeJSON(w, t)
}

func (a *API) adminCreateTeam(w http.ResponseWriter, r *http.Request) {
	var t keystore.Team
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&t); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	if t.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid_request_error", "name is required")
		return
	}
	if err := a.keys.PutTeam(r.Context(), t); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSONStatus(w, http.StatusCreated, t)
}

func (a *API) adminUpdateTeam(w http.ResponseWriter, r *http.Request) {
	var t keystore.Team
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&t); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	t.Name = r.PathValue("name")
	if err := a.keys.PutTeam(r.Context(), t); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, t)
}

func (a *API) adminDeleteTeam(w http.ResponseWriter, r *http.Request) {
	if err := a.keys.DeleteTeam(r.Context(), r.PathValue("name")); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	writeJSON(w, map[string]any{"deleted": true})
}

func (a *API) adminCluster(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"enabled": a.cfg.Cluster.Enabled, "nodes": []any{}}
	if a.cluster != nil {
		out["nodes"] = a.cluster.Nodes(r.Context())
	}
	writeJSON(w, out)
}

func (a *API) adminMCP(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"enabled": a.mcp != nil, "servers": []string{}, "tools": []any{}}
	if a.mcp != nil {
		out["servers"] = a.mcp.ServerNames()
		out["tools"] = a.mcp.Tools(r.Context())
	}
	writeJSON(w, out)
}

func (a *API) adminPlugins(w http.ResponseWriter, r *http.Request) {
	names := a.plugins.Names()
	if names == nil {
		names = []string{}
	}
	writeJSON(w, map[string]any{"plugins": names})
}

func (a *API) info(w http.ResponseWriter, r *http.Request) {
	names := a.plugins.Names()
	if names == nil {
		names = []string{}
	}
	writeJSON(w, map[string]any{
		"auth":      a.gw.AuthEnabled(r.Context()),
		"admin":     a.cfg.Admin.Key != "",
		"oidc":      a.oidc != nil,
		"mcp":       a.mcp != nil,
		"cluster":   a.cfg.Cluster.Enabled,
		"plugins":   names,
		"admin_api": true,
	})
}

func (a *API) authLogin(w http.ResponseWriter, r *http.Request) {
	if a.oidc == nil {
		writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "OIDC login is not enabled")
		return
	}
	state := randomToken(16)
	nonce := randomToken(16)
	setShortCookie(w, "gw_oidc_state", state)
	setShortCookie(w, "gw_oidc_nonce", nonce)
	u, err := a.oidc.AuthURL(r.Context(), state, nonce)
	if err != nil {
		writeError(w, http.StatusBadGateway, "oidc_error", "server_error", "OIDC discovery failed: "+err.Error())
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

func setShortCookie(w http.ResponseWriter, name, value string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
}

func (a *API) authCallback(w http.ResponseWriter, r *http.Request) {
	if a.oidc == nil {
		writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "OIDC login is not enabled")
		return
	}
	q := r.URL.Query()
	sc, err1 := r.Cookie("gw_oidc_state")
	nc, err2 := r.Cookie("gw_oidc_nonce")
	if err1 != nil || sc.Value == "" || subtle.ConstantTimeCompare([]byte(sc.Value), []byte(q.Get("state"))) != 1 {
		writeError(w, http.StatusBadRequest, "invalid_state", "authentication_error", "login state does not match")
		return
	}
	if q.Get("error") != "" {
		writeError(w, http.StatusUnauthorized, "oidc_denied", "authentication_error", "login failed: "+q.Get("error"))
		return
	}
	nonce := ""
	if err2 == nil {
		nonce = nc.Value
	}
	id, err := a.oidc.Exchange(r.Context(), q.Get("code"), nonce)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "oidc_error", "authentication_error", "login failed: "+err.Error())
		return
	}
	tok := a.oidc.SignSession(id, time.Now())
	ttl := int(a.cfg.OIDC.SessionTTL.Duration.Seconds())
	if ttl <= 0 {
		ttl = 86400
	}
	http.SetCookie(w, &http.Cookie{
		Name: oidc.SessionCookie, Value: tok, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: ttl,
		Secure: strings.HasPrefix(a.cfg.OIDC.RedirectURL, "https://"),
	})
	setShortCookie(w, "gw_oidc_state", "")
	setShortCookie(w, "gw_oidc_nonce", "")
	http.Redirect(w, r, "/ui", http.StatusFound)
}

func (a *API) authLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: oidc.SessionCookie, Value: "", Path: "/", HttpOnly: true, MaxAge: -1})
	if r.Method == http.MethodGet {
		http.Redirect(w, r, "/ui", http.StatusFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *API) authMe(w http.ResponseWriter, r *http.Request) {
	id, ok := a.session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "no active session")
		return
	}
	writeJSON(w, id)
}
