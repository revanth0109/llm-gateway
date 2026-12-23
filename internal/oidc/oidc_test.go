package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEmptySessionSecretIsRandom(t *testing.T) {
	a := New(Config{ClientSecret: "known"})
	b := New(Config{ClientSecret: "known"})
	tok := a.SignSession(Identity{Subject: "u1"}, time.Now())
	if _, ok := b.VerifySession(tok); ok {
		t.Fatal("two providers with no session secret must not share sessions")
	}
	known := New(Config{SessionSecret: []byte("known")})
	if _, ok := known.VerifySession(tok); ok {
		t.Fatal("the client secret must not be used as the session secret")
	}
	if _, ok := a.VerifySession(tok); !ok {
		t.Fatal("provider must verify its own session")
	}
}

func TestSessionSignAndVerify(t *testing.T) {
	p := New(Config{Issuer: "https://issuer.example", ClientID: "cid", SessionSecret: []byte("secret")})
	tok := p.SignSession(Identity{Subject: "u1", Email: "a@example.com", Name: "A", Admin: true}, time.Now())
	id, ok := p.VerifySession(tok)
	if !ok || id.Email != "a@example.com" || !id.Admin {
		t.Fatalf("verify = %+v %v", id, ok)
	}
	if _, ok := p.VerifySession(tok + "x"); ok {
		t.Fatal("tampered session must fail")
	}
	other := New(Config{Issuer: "https://issuer.example", ClientID: "cid", SessionSecret: []byte("other")})
	if _, ok := other.VerifySession(tok); ok {
		t.Fatal("session with other secret must fail")
	}
}

func TestVerifyIDTokenRS256(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 srv.URL,
				"authorization_endpoint": srv.URL + "/auth",
				"token_endpoint":         srv.URL + "/token",
				"jwks_uri":               srv.URL + "/jwks",
			})
		case "/jwks":
			n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
			e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())
			_, _ = io.WriteString(w, `{"keys":[{"kid":"k1","kty":"RSA","n":"`+n+`","e":"`+e+`"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sign := func(claims map[string]any) string {
		header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1"})
		body, _ := json.Marshal(claims)
		unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
		sum := sha256.Sum256([]byte(unsigned))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	p := New(Config{Issuer: srv.URL, ClientID: "cid", SessionSecret: []byte("secret")})
	claims := map[string]any{
		"iss": srv.URL, "sub": "u1", "aud": "cid", "exp": time.Now().Add(5 * time.Minute).Unix(),
		"nonce": "n1", "email": "user@example.com", "name": "User",
	}
	id, err := p.VerifyIDToken(context.Background(), sign(claims), "n1")
	if err != nil {
		t.Fatal(err)
	}
	if id.Email != "user@example.com" || id.Subject != "u1" {
		t.Fatalf("identity = %+v", id)
	}
	if _, err := p.VerifyIDToken(context.Background(), sign(claims), "wrong"); err == nil {
		t.Fatal("nonce mismatch must fail")
	}
	bad := map[string]any{
		"iss": srv.URL, "sub": "u1", "aud": "other", "exp": time.Now().Add(time.Minute).Unix(),
	}
	if _, err := p.VerifyIDToken(context.Background(), sign(bad), ""); err == nil {
		t.Fatal("audience mismatch must fail")
	}
}
