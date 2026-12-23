// Package oidc implements a small OpenID Connect login client: discovery,
// authorization-code exchange, ID token check with JWKS and signed sessions.
package oidc

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Issuer         string
	ClientID       string
	ClientSecret   string
	RedirectURL    string
	Scopes         []string
	AllowedDomains []string
	AllowedEmails  []string
	AdminEmails    []string
	SessionSecret  []byte
	SessionTTL     time.Duration
}

type Identity struct {
	Subject string `json:"sub"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Admin   bool   `json:"admin"`
}

type Provider struct {
	cfg    Config
	client *http.Client

	mu     sync.Mutex
	disc   *discovery
	discAt time.Time
	jwks   map[string]*rsa.PublicKey
	jwksAt time.Time
}

type discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

func New(cfg Config) *Provider {
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "email", "profile"}
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 24 * time.Hour
	}
	// Never reuse the client secret as the cookie key. With no configured
	// secret, use a random key for this process; sessions end at restart.
	if len(cfg.SessionSecret) == 0 {
		cfg.SessionSecret = make([]byte, 32)
		_, _ = rand.Read(cfg.SessionSecret)
	}
	return &Provider{cfg: cfg, client: &http.Client{Timeout: 10 * time.Second}}
}

func (p *Provider) Discover(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	if p.disc != nil && time.Since(p.discAt) < 10*time.Minute {
		d := p.disc
		p.mu.Unlock()
		return d, nil
	}
	p.mu.Unlock()

	u := strings.TrimRight(p.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc discovery status %d", resp.StatusCode)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return nil, err
	}
	if d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" {
		return nil, errors.New("oidc discovery is missing endpoints")
	}
	p.mu.Lock()
	p.disc = &d
	p.discAt = time.Now()
	p.mu.Unlock()
	return &d, nil
}

// AuthURL returns the provider login URL for the given state and nonce.
func (p *Provider) AuthURL(ctx context.Context, state, nonce string) (string, error) {
	d, err := p.Discover(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(d.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURL)
	q.Set("scope", strings.Join(p.cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange trades an authorization code for an identity.
func (p *Provider) Exchange(ctx context.Context, code, nonce string) (Identity, error) {
	d, err := p.Discover(ctx)
	if err != nil {
		return Identity{}, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", p.cfg.RedirectURL)
	form.Set("client_id", p.cfg.ClientID)
	form.Set("client_secret", p.cfg.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return Identity{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("oidc token exchange status %d", resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return Identity{}, err
	}
	var id Identity
	if tok.IDToken != "" {
		id, err = p.VerifyIDToken(ctx, tok.IDToken, nonce)
	} else if tok.AccessToken != "" && d.UserinfoEndpoint != "" {
		id, err = p.userinfo(ctx, d.UserinfoEndpoint, tok.AccessToken)
	} else {
		err = errors.New("oidc token response has no id_token")
	}
	if err != nil {
		return Identity{}, err
	}
	if err := p.allowed(id.Email); err != nil {
		return Identity{}, err
	}
	id.Admin = p.IsAdmin(id.Email)
	return id, nil
}

func (p *Provider) userinfo(ctx context.Context, endpoint, token string) (Identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := p.client.Do(req)
	if err != nil {
		return Identity{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("oidc userinfo status %d", resp.StatusCode)
	}
	var id Identity
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&id); err != nil {
		return Identity{}, err
	}
	return id, nil
}

func (p *Provider) allowed(email string) error {
	if len(p.cfg.AllowedEmails) == 0 && len(p.cfg.AllowedDomains) == 0 {
		return nil
	}
	for _, want := range p.cfg.AllowedEmails {
		if strings.EqualFold(want, email) {
			return nil
		}
	}
	if at := strings.LastIndex(email, "@"); at >= 0 && len(p.cfg.AllowedDomains) > 0 {
		domain := email[at+1:]
		for _, want := range p.cfg.AllowedDomains {
			if strings.EqualFold(want, domain) {
				return nil
			}
		}
	}
	return fmt.Errorf("email %q is not allowed", email)
}

func (p *Provider) IsAdmin(email string) bool {
	for _, want := range p.cfg.AdminEmails {
		if strings.EqualFold(want, email) {
			return true
		}
	}
	return false
}

// VerifyIDToken checks an RS256 ID token and returns its identity.
func (p *Provider) VerifyIDToken(ctx context.Context, raw, nonce string) (Identity, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Identity{}, errors.New("id token is not a JWT")
	}
	head, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Identity{}, err
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(head, &hdr); err != nil {
		return Identity{}, err
	}
	if hdr.Alg != "RS256" {
		return Identity{}, fmt.Errorf("unsupported id token alg %q", hdr.Alg)
	}
	key, err := p.key(ctx, hdr.Kid)
	if err != nil {
		return Identity{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Identity{}, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return Identity{}, errors.New("id token signature is invalid")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Identity{}, err
	}
	var claims struct {
		Iss   string          `json:"iss"`
		Sub   string          `json:"sub"`
		Aud   json.RawMessage `json:"aud"`
		Exp   int64           `json:"exp"`
		Nonce string          `json:"nonce"`
		Email string          `json:"email"`
		Name  string          `json:"name"`
	}
	if err := json.Unmarshal(body, &claims); err != nil {
		return Identity{}, err
	}
	if strings.TrimRight(claims.Iss, "/") != strings.TrimRight(p.cfg.Issuer, "/") {
		return Identity{}, errors.New("id token issuer does not match")
	}
	if !audienceHas(claims.Aud, p.cfg.ClientID) {
		return Identity{}, errors.New("id token audience does not match")
	}
	if claims.Exp <= time.Now().Unix() {
		return Identity{}, errors.New("id token is expired")
	}
	if nonce != "" && claims.Nonce != nonce {
		return Identity{}, errors.New("id token nonce does not match")
	}
	return Identity{Subject: claims.Sub, Email: claims.Email, Name: claims.Name}, nil
}

func audienceHas(raw json.RawMessage, want string) bool {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s == want
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		for _, v := range list {
			if v == want {
				return true
			}
		}
	}
	return false
}

func (p *Provider) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	p.mu.Lock()
	k := p.jwks[kid]
	fresh := time.Since(p.jwksAt) < 10*time.Minute
	p.mu.Unlock()
	if k != nil && fresh {
		return k, nil
	}
	if err := p.fetchJWKS(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if k := p.jwks[kid]; k != nil {
		return k, nil
	}
	if len(p.jwks) == 1 && kid == "" {
		for _, only := range p.jwks {
			return only, nil
		}
	}
	return nil, fmt.Errorf("no oidc signing key for kid %q", kid)
}

func (p *Provider) fetchJWKS(ctx context.Context) error {
	d, err := p.Discover(ctx)
	if err != nil {
		return err
	}
	if d.JWKSURI == "" {
		return errors.New("oidc discovery has no jwks_uri")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.JWKSURI, nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc jwks status %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		if e == 0 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}
	}
	if len(keys) == 0 {
		return errors.New("oidc jwks has no RSA keys")
	}
	p.mu.Lock()
	p.jwks = keys
	p.jwksAt = time.Now()
	p.mu.Unlock()
	return nil
}

// SessionCookie is the name of the signed login cookie.
const SessionCookie = "gw_session"

type sessionClaims struct {
	Identity
	Exp int64 `json:"exp"`
}

// SignSession builds a signed session token that holds the identity.
func (p *Provider) SignSession(id Identity, now time.Time) string {
	claims := sessionClaims{Identity: id, Exp: now.Add(p.cfg.SessionTTL).Unix()}
	raw, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, p.cfg.SessionSecret)
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig
}

// VerifySession checks the signature and expiry of a session token.
func (p *Provider) VerifySession(token string) (Identity, bool) {
	payload, sigPart, ok := strings.Cut(token, ".")
	if !ok {
		return Identity{}, false
	}
	want, err := base64.RawURLEncoding.DecodeString(sigPart)
	if err != nil {
		return Identity{}, false
	}
	mac := hmac.New(sha256.New, p.cfg.SessionSecret)
	mac.Write([]byte(payload))
	if subtle.ConstantTimeCompare(mac.Sum(nil), want) != 1 {
		return Identity{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return Identity{}, false
	}
	var claims sessionClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return Identity{}, false
	}
	if claims.Exp <= time.Now().Unix() {
		return Identity{}, false
	}
	return claims.Identity, true
}
