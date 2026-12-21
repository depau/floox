package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/books"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/gateway"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/notes"
	"github.com/depau/floox/internal/page/fixturegen"
	"github.com/depau/floox/internal/web"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// fakeGateway is the Sync Gateway admin document API that Publish writes through.
type fakeGateway struct {
	mu   sync.Mutex
	docs map[string]map[string]any
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/neocloud/"))
	switch r.Method {
	case "GET":
		doc, ok := f.docs[id]
		if !ok {
			http.Error(w, `{"error":"not_found"}`, 404)
			return
		}
		json.NewEncoder(w).Encode(doc)
	case "PUT":
		var doc map[string]any
		json.NewDecoder(r.Body).Decode(&doc)
		doc["_rev"] = fmt.Sprintf("%d-x", len(f.docs)+1)
		f.docs[id] = doc
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id, "rev": doc["_rev"]})
	}
}

const uid = "aaaa1111bbbb2222cccc"

func TestMCPOverOAuth(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	gs := httptest.NewServer(&fakeGateway{docs: map[string]map[string]any{}})
	t.Cleanup(gs.Close)
	dir := t.TempDir()
	blobs := blob.NewLocal(filepath.Join(dir, "blobs"))
	devices := &device.Service{DB: db, Objects: blobs}
	j := journal.New(db, gateway.New(gateway.Config{AdminURL: gs.URL, Username: "admin", Password: "pw", Database: "neocloud"}))
	ts := httptest.NewUnstartedServer(nil)
	base := "http://" + ts.Listener.Addr().String()
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: base}, Mux: http.NewServeMux()}
	var cookies [2]*http.Cookie
	var csrf [2]string
	for i, name := range []string{"alice", "bob"} {
		u, err := auth.AddUser(ctx, db, name+"@floox.test", name, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE users SET id = ?, boox_uid = ? WHERE id = ?`, name, uid+name, u.ID); err != nil {
			t.Fatal(err)
		}
		u.ID = name
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(ctx, rec, u); err != nil {
			t.Fatal(err)
		}
		cookies[i] = rec.Result().Cookies()[0]
		if err = db.QueryRow(`SELECT csrf FROM sessions WHERE user_id = ?`, name).Scan(&csrf[i]); err != nil {
			t.Fatal(err)
		}
	}
	noteService := notes.Register(srv, j, devices, blobs, dir)
	t.Cleanup(noteService.Close)
	Register(srv, books.Register(srv, j, devices), noteService)
	t.Cleanup(func() { web.AuthorisedApps = nil })
	ts.Config.Handler = web.Gzip(srv.Sessions(srv.Mux))
	ts.Start()
	t.Cleanup(ts.Close)

	// A synthetic notebook synced by alice's tablet.
	f := fixturegen.Notebook(7, 2)
	var meta map[string]any
	json.Unmarshal(f.Metadata, &meta)
	notebook := meta["uniqueId"].(string)
	meta["_id"], meta["user"], meta["dbId"] = notebook, uid+"alice", uid+"alice-NOTE_TREE"
	for key, raw := range f.Assets {
		if err := devices.PutObject(ctx, "alice", uid+"alice/note/"+notebook+"/"+key, "", raw); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(meta)
	if err := j.Ingest(ctx, "alice", journal.Doc{DocID: notebook, Rev: "1-fixture", Body: raw}); err != nil {
		t.Fatal(err)
	}

	book := bytes.Repeat([]byte("walden"), 2000)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(book) }))
	t.Cleanup(files.Close)

	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(user int, method, target string, form url.Values) *http.Response {
		t.Helper()
		var body io.Reader
		if form != nil {
			form.Set("csrf", csrf[user])
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, target, body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookies[user])
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	connect := func(user int) (*sdk.ClientSession, *mcpauth.AuthorizationCodeHandler) {
		t.Helper()
		handler, err := mcpauth.NewAuthorizationCodeHandler(&mcpauth.AuthorizationCodeHandlerConfig{
			DynamicClientRegistrationConfig: &mcpauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
				RedirectURIs: []string{"http://127.0.0.1/callback"}, ClientName: "Test client", TokenEndpointAuthMethod: "none",
				GrantTypes: []string{"authorization_code", "refresh_token"}}},
			AuthorizationCodeFetcher: func(ctx context.Context, args *mcpauth.AuthorizationArgs) (*mcpauth.AuthorizationResult, error) {
				if resp := send(user, "GET", args.URL, nil); resp.StatusCode != 200 {
					return nil, fmt.Errorf("consent page: HTTP %d", resp.StatusCode)
				}
				u, _ := url.Parse(args.URL)
				form := u.Query()
				form.Set("action", "allow")
				resp := send(user, "POST", base+"/oauth/authorize", form)
				back, err := url.Parse(resp.Header.Get("Location"))
				if err != nil || resp.StatusCode != 303 {
					return nil, fmt.Errorf("authorize: HTTP %d %v", resp.StatusCode, err)
				}
				q := back.Query()
				return &mcpauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx,
			&sdk.StreamableClientTransport{Endpoint: base + "/mcp", OAuthHandler: handler, DisableStandaloneSSE: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		return session, handler
	}
	call := func(session *sdk.ClientSession, name string, args map[string]any, out any) *sdk.CallToolResult {
		t.Helper()
		res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if out != nil {
			if res.IsError {
				t.Fatalf("%s: %+v", name, res.Content[0])
			}
			raw, _ := json.Marshal(res.StructuredContent)
			if err = json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
		return res
	}

	alice, aliceAuth := connect(0)
	var added addedOut
	call(alice, "add_book_from_url", map[string]any{"url": files.URL + "/books/Walden.epub"}, &added)
	var listed listBooksOut
	call(alice, "list_books", map[string]any{"query": "walden"}, &listed)
	if len(listed.Books) != 1 || listed.Books[0].ID != added.ID || listed.Books[0].Title != "Walden" || listed.Books[0].Size != int64(len(book)) {
		t.Fatalf("list_books = %+v, added %q", listed, added.ID)
	}
	var entries notebooksOut
	call(alice, "list_notebooks", nil, &entries)
	if len(entries.Entries) != 1 || entries.Entries[0].ID != notebook || entries.Entries[0].Count != 2 {
		t.Fatalf("list_notebooks = %+v", entries)
	}
	res := call(alice, "get_notebook_page", map[string]any{"id": notebook, "page": 2}, nil)
	if image, ok := res.Content[0].(*sdk.ImageContent); !ok || image.MIMEType != "image/png" {
		t.Fatalf("get_notebook_page = %+v", res.Content[0])
	} else if _, err := png.Decode(bytes.NewReader(image.Data)); err != nil {
		t.Fatal(err)
	}

	bob, _ := connect(1)
	call(bob, "list_books", nil, &listed)
	call(bob, "list_notebooks", nil, &entries)
	if len(listed.Books) != 0 || len(entries.Entries) != 0 {
		t.Fatalf("bob sees %+v and %+v", listed, entries)
	}
	for name, args := range map[string]map[string]any{"get_book": {"id": added.ID}, "get_notebook_page": {"id": notebook}, "move_book_to_shelf": {"id": added.ID}} {
		if !call(bob, name, args, nil).IsError {
			t.Fatalf("bob's %s reached alice's data", name)
		}
	}

	var client string
	if err := db.QueryRow(`SELECT DISTINCT client_id FROM oauth_tokens WHERE user_id = 'alice'`).Scan(&client); err != nil {
		t.Fatal(err)
	}
	token := func(form url.Values) (*http.Response, map[string]any) {
		t.Helper()
		form.Set("client_id", client)
		resp, err := http.PostForm(base+"/oauth/token", form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// A code is bound to its PKCE challenge and dies on first use.
	sum := sha256.Sum256([]byte("right verifier"))
	resp := send(0, "POST", base+"/oauth/authorize", url.Values{"client_id": {client}, "redirect_uri": {"http://127.0.0.1/callback"}, "response_type": {"code"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "action": {"allow"}})
	back, _ := url.Parse(resp.Header.Get("Location"))
	code := back.Query().Get("code")
	if r, _ := token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {"wrong verifier"}}); r.StatusCode != 400 {
		t.Fatalf("wrong verifier: HTTP %d", r.StatusCode)
	}
	if r, _ := token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {"right verifier"}}); r.StatusCode != 400 {
		t.Fatalf("spent code: HTTP %d", r.StatusCode)
	}

	// Refresh tokens rotate.
	source, err := aliceAuth.TokenSource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, err := source.Token()
	if err != nil {
		t.Fatal(err)
	}
	r, rotated := token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first.RefreshToken}})
	if r.StatusCode != 200 || rotated["access_token"] == "" {
		t.Fatalf("refresh: HTTP %d", r.StatusCode)
	}
	if r, _ = token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first.RefreshToken}}); r.StatusCode != 400 {
		t.Fatalf("reused refresh token: HTTP %d", r.StatusCode)
	}

	rpc := func(access string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+access)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r = rpc(rotated["access_token"].(string)); r.StatusCode != 200 {
		t.Fatalf("rotated token: HTTP %d", r.StatusCode)
	}

	apps, err := web.AuthorisedApps(ctx, "alice")
	if err != nil || len(apps) != 1 || apps[0].ID != client || apps[0].Name != "Test client" {
		t.Fatalf("authorised apps = %+v, %v", apps, err)
	}
	if r = send(0, "POST", base+"/settings/account/apps", url.Values{"id": {client}}); r.StatusCode != 303 {
		t.Fatalf("revoke: HTTP %d", r.StatusCode)
	}
	for _, access := range []string{first.AccessToken, rotated["access_token"].(string)} {
		r = rpc(access)
		if r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), `resource_metadata="`+base+`/.well-known/oauth-protected-resource"`) {
			t.Fatalf("revoked token: HTTP %d %q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
		}
	}
	if apps, err = web.AuthorisedApps(ctx, "alice"); err != nil || len(apps) != 0 {
		t.Fatalf("apps after revoke = %+v, %v", apps, err)
	}
}
