// Package mcp serves the Library and Notes to MCP clients: streamable HTTP
// at /mcp behind OAuth (dynamic client registration, authorization code with
// PKCE S256, rotating refresh tokens). Clients are public; tokens are stored
// hashed.
package mcp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	codeTTL    = 10 * time.Minute
	accessTTL  = time.Hour
	refreshTTL = 30 * 24 * time.Hour
)

type Service struct {
	srv    *web.Server
	books  *books.Service
	notes  *notes.Service
	issuer string
}

// Register installs the OAuth endpoints, /mcp, the account page's
// authorised apps and the account menu's MCP URL.
func Register(srv *web.Server, b *books.Service, n *notes.Service) {
	s := &Service{srv: srv, books: b, notes: n, issuer: srv.Config.PublicURL}
	server := s.server()
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 20,
		// Every request carries a bearer token, so a rebound DNS name gains nothing;
		// the check would refuse reverse proxies on loopback.
		DisableLocalhostProtection: true,
	})
	protected := mcpauth.RequireBearerToken(s.verify, &mcpauth.RequireBearerTokenOptions{ResourceMetadataURL: s.issuer + "/.well-known/oauth-protected-resource"})
	web.AuthorisedApps = s.apps
	srv.MCPURL = s.issuer + "/mcp"
	srv.Register(web.RailItem{},
		web.Route{Pattern: "GET /.well-known/oauth-authorization-server", Handler: http.HandlerFunc(s.metadata)},
		web.Route{Pattern: "GET /.well-known/oauth-protected-resource", Handler: mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource: s.issuer + "/mcp", AuthorizationServers: []string{s.issuer}, BearerMethodsSupported: []string{"header"}, ResourceName: "Floox"})},
		web.Route{Pattern: "POST /oauth/register", Handler: http.HandlerFunc(s.register)},
		web.Route{Pattern: "GET /oauth/authorize", Handler: srv.Require(http.HandlerFunc(s.authorize))},
		web.Route{Pattern: "POST /oauth/authorize", Handler: srv.Require(http.HandlerFunc(s.authorize))},
		web.Route{Pattern: "POST /oauth/token", Handler: http.HandlerFunc(s.token)},
		web.Route{Pattern: "POST /settings/account/apps", Handler: srv.Require(http.HandlerFunc(s.revoke))},
		web.Route{Pattern: "/mcp", Handler: protected(handler)})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func oauthError(w http.ResponseWriter, code string) {
	writeJSON(w, 400, map[string]string{"error": code})
}

func (s *Service) metadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, &oauthex.AuthServerMeta{
		Issuer: s.issuer, AuthorizationEndpoint: s.issuer + "/oauth/authorize", TokenEndpoint: s.issuer + "/oauth/token",
		RegistrationEndpoint: s.issuer + "/oauth/register", ResponseTypesSupported: []string{"code"},
		GrantTypesSupported: []string{"authorization_code", "refresh_token"}, TokenEndpointAuthMethodsSupported: []string{"none"},
		CodeChallengeMethodsSupported: []string{"S256"}, AuthorizationResponseIssParameterSupported: true,
	})
}

// register is RFC 7591 dynamic registration of a public client.
func (s *Service) register(w http.ResponseWriter, r *http.Request) {
	var m oauthex.ClientRegistrationMetadata
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&m); err != nil || len(m.RedirectURIs) == 0 || len(m.RedirectURIs) > 10 || len(m.ClientName) > 200 {
		oauthError(w, "invalid_client_metadata")
		return
	}
	for _, raw := range m.RedirectURIs {
		if u, err := url.Parse(raw); err != nil || !u.IsAbs() || u.Fragment != "" || len(raw) > 2000 {
			oauthError(w, "invalid_redirect_uri")
			return
		}
	}
	m.ClientName = strings.TrimSpace(m.ClientName)
	if m.ClientName == "" {
		u, _ := url.Parse(m.RedirectURIs[0])
		m.ClientName = u.Host
	}
	uris, _ := json.Marshal(m.RedirectURIs)
	id, now := uuid.Must(uuid.NewV7()).String(), time.Now()
	if _, err := s.srv.DB.ExecContext(r.Context(), `INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?)`, id, m.ClientName, string(uris), now.UnixMilli()); err != nil {
		http.Error(w, "Could not register the app.", 500)
		return
	}
	m.TokenEndpointAuthMethod, m.GrantTypes, m.ResponseTypes = "none", []string{"authorization_code", "refresh_token"}, []string{"code"}
	writeJSON(w, 201, &oauthex.ClientRegistrationResponse{ClientRegistrationMetadata: m, ClientID: id, ClientIDIssuedAt: now})
}

type consent struct {
	Name, Host string
	Fields     map[string]string
}

// authorize shows the consent page (GET) and answers it (POST), redirecting
// back to the client with a code or an error.
func (s *Service) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		q = r.PostForm
	}
	var name, raw string
	var uris []string
	err := s.srv.DB.QueryRowContext(r.Context(), `SELECT name, redirect_uris FROM oauth_clients WHERE id = ?`, q.Get("client_id")).Scan(&name, &raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &uris)
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(uris) == 1 {
		redirect = uris[0]
	}
	if err != nil || !slices.Contains(uris, redirect) {
		http.Error(w, "Unknown app or return address.", 400)
		return
	}
	back := func(key, value string) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set(key, value)
		v.Set("iss", s.issuer)
		if state := q.Get("state"); state != "" {
			v.Set("state", state)
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusSeeOther)
	}
	switch {
	case q.Get("response_type") != "code":
		back("error", "unsupported_response_type")
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		back("error", "invalid_request")
	case r.Method == http.MethodGet:
		u, _ := url.Parse(redirect)
		host := u.Host
		if host == "" {
			host = u.Scheme + ":"
		}
		fields := map[string]string{"client_id": q.Get("client_id"), "redirect_uri": redirect, "state": q.Get("state"),
			"response_type": "code", "code_challenge": q.Get("code_challenge"), "code_challenge_method": "S256"}
		p := s.srv.Page(r, "Connect "+name, "", consent{Name: name, Host: host, Fields: fields})
		p.Bare = true
		web.Render(w, 200, "oauth_consent", p)
	case q.Get("action") != "allow":
		back("error", "access_denied")
	default:
		code := auth.RandomToken()
		if _, err = s.srv.DB.ExecContext(r.Context(), `INSERT INTO oauth_codes (code_hash, client_id, user_id, redirect_uri, challenge, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			web.TokenHash(code), q.Get("client_id"), web.UserFrom(r.Context()).ID, redirect, q.Get("code_challenge"), time.Now().Add(codeTTL).UnixMilli()); err != nil {
			http.Error(w, "Could not authorise the app.", 500)
			return
		}
		back("code", code)
	}
}

// token redeems a code (with its PKCE verifier) or a refresh token, which is
// rotated, for a new access and refresh token pair.
func (s *Service) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, "invalid_request")
		return
	}
	form, ctx, now := r.PostForm, r.Context(), time.Now()
	client := form.Get("client_id")
	var user string
	var expires int64
	var err error
	// take reads one single-use row, then deletes it: of two concurrent
	// redemptions only one deletes it.
	take := func(table, key, hash, columns string, dest ...any) error {
		err := s.srv.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM `+table+` WHERE `+key+` = ? AND client_id = ?`, hash, client).Scan(dest...)
		if err != nil {
			return err
		}
		res, err := s.srv.DB.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+key+` = ?`, hash)
		if err == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				err = sql.ErrNoRows
			}
		}
		return err
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		var redirect, challenge string
		err = take("oauth_codes", "code_hash", web.TokenHash(form.Get("code")), "user_id, expires_at, redirect_uri, challenge", &user, &expires, &redirect, &challenge)
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if err == nil && (base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || (form.Get("redirect_uri") != "" && form.Get("redirect_uri") != redirect)) {
			err = errors.New("mismatch")
		}
	case "refresh_token":
		err = take("oauth_tokens", "refresh = TRUE AND token_hash", web.TokenHash(form.Get("refresh_token")), "user_id, expires_at", &user, &expires)
	default:
		oauthError(w, "unsupported_grant_type")
		return
	}
	if err != nil || expires < now.UnixMilli() {
		oauthError(w, "invalid_grant")
		return
	}
	access, refresh := auth.RandomToken(), auth.RandomToken()
	if _, err = s.srv.DB.ExecContext(ctx, `INSERT INTO oauth_tokens (token_hash, refresh, client_id, user_id, expires_at) VALUES (?, FALSE, ?, ?, ?), (?, TRUE, ?, ?, ?)`,
		web.TokenHash(access), client, user, now.Add(accessTTL).UnixMilli(), web.TokenHash(refresh), client, user, now.Add(refreshTTL).UnixMilli()); err != nil {
		http.Error(w, "Could not issue tokens.", 500)
		return
	}
	s.srv.DB.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE expires_at < ?`, now.UnixMilli())
	s.srv.DB.ExecContext(ctx, `DELETE FROM oauth_codes WHERE expires_at < ?`, now.UnixMilli())
	writeJSON(w, 200, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()), "refresh_token": refresh})
}

func (s *Service) verify(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	var user string
	var expires int64
	err := s.srv.DB.QueryRowContext(ctx, `SELECT user_id, expires_at FROM oauth_tokens WHERE token_hash = ? AND refresh = FALSE AND expires_at > ?`, web.TokenHash(token), time.Now().UnixMilli()).Scan(&user, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, mcpauth.ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	return &mcpauth.TokenInfo{UserID: user, Expiration: time.UnixMilli(expires)}, nil
}

func (s *Service) apps(ctx context.Context, user string) ([]web.App, error) {
	var apps []web.App
	err := s.srv.DB.NewRaw(`SELECT DISTINCT c.id, c.name FROM oauth_clients c JOIN oauth_tokens t ON t.client_id = c.id WHERE t.user_id = ? AND t.expires_at > ? ORDER BY c.name, c.id`, user, time.Now().UnixMilli()).Scan(ctx, &apps)
	return apps, err
}

func (s *Service) revoke(w http.ResponseWriter, r *http.Request) {
	if _, err := s.srv.DB.ExecContext(r.Context(), `DELETE FROM oauth_tokens WHERE user_id = ? AND client_id = ?`, web.UserFrom(r.Context()).ID, r.PostForm.Get("id")); err != nil {
		http.Error(w, "Could not revoke the app.", 500)
		return
	}
	http.Redirect(w, r, "/settings/account", http.StatusSeeOther)
}
