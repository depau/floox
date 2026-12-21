package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestOIDCCallback(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                                string
		known, linked, verified, dex, admin bool
		claim, required                     any // groups and roles claims
		requiredValues                      []string
		subject, nonce, state               string
		denied                              bool
	}{
		{name: "subject wins without verified email", known: true, linked: true, subject: "subject", verified: false},
		{name: "verified email links", known: true, verified: true, subject: "subject"},
		{name: "unverified email denied", known: true, subject: "subject", denied: true},
		{name: "unknown denied", verified: true, subject: "subject", denied: true},
		{name: "admin groups", known: true, verified: true, subject: "subject", claim: []string{"reader", "owners"}, admin: true},
		{name: "admin string", known: true, verified: true, subject: "subject", claim: "owners", admin: true},
		{name: "admin removed", known: true, verified: true, subject: "subject", claim: []string{"reader"}},
		{name: "dex stored name", known: true, verified: true, subject: "subject", dex: true, admin: true},
		{name: "wrong nonce", known: true, verified: true, subject: "subject", nonce: "wrong", denied: true},
		{name: "wrong state", known: true, verified: true, subject: "subject", state: "wrong", denied: true},
		{name: "required claim missing", known: true, verified: true, subject: "subject", requiredValues: []string{"readers"}, denied: true},
		{name: "required claim mismatch", known: true, verified: true, subject: "subject", required: "guests", requiredValues: []string{"readers"}, denied: true},
		{name: "required claim list match", known: true, verified: true, subject: "subject", required: []string{"guests", "readers"}, requiredValues: []string{"readers"}},
		{name: "required claim gates linked user", known: true, linked: true, subject: "subject", required: []string{"guests"}, requiredValues: []string{"readers"}, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := dbtest.Open(t)
			ctx := context.Background()
			var issuer, nonce, challenge string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
				case "/keys":
					json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "fixture", Algorithm: "RS256", Use: "sig"}}})
				case "/token":
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) != challenge {
						t.Error("PKCE mismatch")
					}
					tokenNonce := nonce
					if tc.nonce != "" {
						tokenNonce = tc.nonce
					}
					signed, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": tc.subject, "aud": "floox", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": tokenNonce, "email": "alice@example.test", "email_verified": tc.verified, "name": "Identity Name", "groups": tc.claim, "roles": tc.required}).Serialize()
					if err != nil {
						t.Error(err)
					}
					json.NewEncoder(w).Encode(map[string]any{"access_token": "synthetic-access", "token_type": "Bearer", "id_token": signed})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			issuer = "https://idp.invalid"
			cfg := config.Config{PublicURL: "https://floox.example", OIDCIssuer: issuer, OIDCInternalURL: server.URL, OIDCClientID: "floox", OIDCClientSecret: "synthetic", OIDCAdminClaim: "groups", OIDCAdminValues: []string{"owners"}}
			if tc.requiredValues != nil {
				cfg.OIDCRequiredClaim, cfg.OIDCRequiredValues = "roles", tc.requiredValues
			}
			if tc.dex {
				cfg.DexGRPCAddr = "unused"
			}
			if tc.known {
				user, err := auth.AddUser(ctx, database, "alice@example.test", "Stored Name", true)
				if err != nil {
					t.Fatal(err)
				}
				if tc.linked {
					user.OIDCIssuer = issuer
					user.OIDCSubject = tc.subject
					if _, err = database.NewUpdate().Model(user).Column("oidc_issuer", "oidc_subject").WherePK().Exec(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			sealer, err := config.LoadSealer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			provider, err := auth.NewOIDC(ctx, cfg, database, sealer)
			if err != nil {
				t.Fatal(err)
			}
			start := httptest.NewRecorder()
			provider.Start(start, httptest.NewRequest("GET", "/auth/start", nil))
			redirect, err := url.Parse(start.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			nonce = redirect.Query().Get("nonce")
			challenge = redirect.Query().Get("code_challenge")
			state := redirect.Query().Get("state")
			if nonce == "" || challenge == "" || redirect.Query().Get("code_challenge_method") != "S256" || redirect.Query().Get("scope") != "openid email profile groups" {
				t.Fatal("missing OIDC/PKCE parameters")
			}
			if tc.state != "" {
				state = tc.state
			}
			request := httptest.NewRequest("GET", "/auth/callback?code=fixture&state="+url.QueryEscape(state), nil)
			for _, cookie := range start.Result().Cookies() {
				if !cookie.HttpOnly || !cookie.Secure || cookie.MaxAge != 600 {
					t.Fatal("unsafe OIDC cookie")
				}
				request.AddCookie(cookie)
			}
			user, _, err := provider.Callback(httptest.NewRecorder(), request)
			if tc.denied {
				if err == nil {
					t.Fatal("callback accepted denied user/session")
				}
				want := auth.ErrNotAllowed
				if tc.requiredValues != nil {
					want = auth.ErrClaimRequired
				}
				if tc.nonce == "" && tc.state == "" && !errors.Is(err, want) {
					t.Fatalf("unexpected denial: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			expectedName := "Identity Name"
			if tc.dex {
				expectedName = "Stored Name"
			}
			if user.Name != expectedName || user.IsAdmin != tc.admin || user.OIDCSubject != tc.subject || user.OIDCIssuer != issuer {
				t.Fatalf("wrong user: %+v", user)
			}
		})
	}
}

func TestBootstrapAndAdminValues(t *testing.T) {
	database := dbtest.Open(t)
	ctx := context.Background()
	if err := auth.Bootstrap(ctx, database, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := auth.Bootstrap(ctx, database, "another@example.test"); err != nil {
		t.Fatal(err)
	}
	count, err := database.NewSelect().Model((*auth.User)(nil)).Count(ctx)
	if err != nil || count != 1 {
		t.Fatalf("bootstrap count %d %v", count, err)
	}
	if auth.HasAdminValue([]any{1, false, "reader"}, []string{"owners"}) {
		t.Fatal("invalid claim granted admin")
	}
	user, err := auth.MatchIdentity(ctx, database, "issuer", "subject", "owner@example.test", "", true, false, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if user.Name != "owner" || !user.IsAdmin {
		t.Fatal("fallback name or stored admin lost")
	}
}
