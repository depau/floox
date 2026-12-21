package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	oidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/depau/floox/internal/config"
	"github.com/uptrace/bun"
	"golang.org/x/oauth2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func RandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type OIDC struct {
	cfg      config.Config
	database *bun.DB
	sealer   *config.Sealer
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
}

type rewriteTransport struct{ issuer, internal string }

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	raw := r.URL.String()
	if raw == t.issuer || strings.HasPrefix(raw, t.issuer+"/") {
		clone := r.Clone(r.Context())
		u, err := url.Parse(t.internal + strings.TrimPrefix(raw, t.issuer))
		if err != nil {
			return nil, err
		}
		clone.URL = u
		clone.Host = u.Host
		r = clone
	}
	return http.DefaultTransport.RoundTrip(r)
}

func NewOIDC(ctx context.Context, cfg config.Config, database *bun.DB, sealer *config.Sealer) (*OIDC, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	if cfg.OIDCInternalURL != "" {
		client.Transport = rewriteTransport{strings.TrimRight(cfg.OIDCIssuer, "/"), cfg.OIDCInternalURL}
	}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, cfg.OIDCIssuer)
	if err != nil {
		return nil, err
	}
	scopes := []string{oidc.ScopeOpenID, "email", "profile"}
	if cfg.OIDCAdminClaim == "groups" || cfg.OIDCRequiredClaim == "groups" {
		scopes = append(scopes, "groups")
	}
	return &OIDC{cfg: cfg, database: database, sealer: sealer, client: client, verifier: provider.Verifier(&oidc.Config{ClientID: cfg.OIDCClientID}), oauth: oauth2.Config{ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret, RedirectURL: cfg.PublicURL + "/auth/callback", Scopes: scopes, Endpoint: provider.Endpoint()}}, nil
}

// ErrClaimRequired refuses a sign-in whose ID token lacks the required claim value.
var ErrClaimRequired = errors.New("Sign-in failed. Your account is not allowed to use this server.")

type loginState struct {
	State, Nonce, Verifier, Next string
	Expires                      int64
}

// LocalPath returns p when it is a path on this server, else "", so a
// return-to address cannot send the browser to another site.
func LocalPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return ""
	}
	if u, err := url.Parse(p); err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return p
}

// Start begins sign-in; the "next" query, when a local path, is where Callback
// sends the browser afterwards.
func (o *OIDC) Start(w http.ResponseWriter, r *http.Request) {
	state := loginState{State: RandomToken(), Nonce: RandomToken(), Verifier: oauth2.GenerateVerifier(), Next: LocalPath(r.URL.Query().Get("next")), Expires: time.Now().Add(10 * time.Minute).Unix()}
	raw, _ := json.Marshal(state)
	sealed, err := o.sealer.Seal(raw)
	if err != nil {
		http.Error(w, "Could not start sign-in.", 500)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "floox_oidc", Value: sealed, Path: "/auth/", HttpOnly: true, Secure: o.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, o.oauth.AuthCodeURL(state.State, oidc.Nonce(state.Nonce), oauth2.S256ChallengeOption(state.Verifier)), http.StatusFound)
}

// Callback finishes sign-in, returning the user and the local path to return to ("" for none).
func (o *OIDC) Callback(w http.ResponseWriter, r *http.Request) (*User, string, error) {
	cookie, err := r.Cookie("floox_oidc")
	http.SetCookie(w, &http.Cookie{Name: "floox_oidc", Path: "/auth/", Value: "", HttpOnly: true, Secure: o.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
	if err != nil {
		return nil, "", errors.New("Sign-in expired. Try again.")
	}
	raw, err := o.sealer.Open(cookie.Value)
	if err != nil {
		return nil, "", errors.New("Invalid sign-in session.")
	}
	var state loginState
	if json.Unmarshal(raw, &state) != nil || state.Expires < time.Now().Unix() || state.State == "" || subtle.ConstantTimeCompare([]byte(state.State), []byte(r.URL.Query().Get("state"))) != 1 {
		return nil, "", errors.New("Invalid or expired sign-in session.")
	}
	user, err := o.identify(r, state)
	if err != nil {
		return nil, "", err
	}
	return user, state.Next, nil
}

func (o *OIDC) identify(r *http.Request, state loginState) (*User, error) {
	ctx := oidc.ClientContext(r.Context(), o.client)
	token, err := o.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(state.Verifier))
	if err != nil {
		return nil, errors.New("Sign-in failed. Try again.")
	}
	encoded, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("Missing identity token.")
	}
	id, err := o.verifier.Verify(ctx, encoded)
	if err != nil {
		return nil, errors.New("Invalid identity token.")
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(state.Nonce)) != 1 {
		return nil, errors.New("Invalid sign-in nonce.")
	}
	var claims map[string]any
	if err = id.Claims(&claims); err != nil {
		return nil, err
	}
	if o.cfg.OIDCRequiredClaim != "" && !HasAdminValue(claims[o.cfg.OIDCRequiredClaim], o.cfg.OIDCRequiredValues) {
		return nil, ErrClaimRequired
	}
	email, _ := claims["email"].(string)
	name, _ := claims["name"].(string)
	verified, _ := claims["email_verified"].(bool)
	return MatchIdentity(ctx, o.database, id.Issuer, id.Subject, email, name, verified, o.cfg.DexMode(), o.cfg.OIDCAdminClaim, o.cfg.OIDCAdminValues, claims)
}
