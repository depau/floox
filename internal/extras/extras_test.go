package extras

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"html/template"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
)

type published struct {
	user, id string
	body     map[string]any
}

type harness struct {
	s       *Service
	handler http.Handler
	cookies [2]*http.Cookie
	csrf    [2]string
	sent    []published
}

var users = []string{"alice", "bob"}

func setup(t *testing.T) *harness {
	t.Helper()
	db := dbtest.Open(t)
	dir := t.TempDir()
	sealer, err := config.LoadSealer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &web.Server{DB: db, Config: config.Config{PublicURL: "https://floox.test", DataDir: dir}, Mux: http.NewServeMux()}
	h := &harness{}
	ctx := context.Background()
	for i, id := range users {
		user, err := auth.AddUser(ctx, db, id+"@floox.test", id, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`UPDATE users SET id = ?, boox_uid = ? WHERE id = ?`, id, "uid"+id, user.ID); err != nil {
			t.Fatal(err)
		}
		user.ID = id
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(ctx, rec, user); err != nil {
			t.Fatal(err)
		}
		h.cookies[i] = rec.Result().Cookies()[0]
		if err = db.NewSelect().Table("sessions").Column("csrf").Where("user_id = ?", id).Scan(ctx, &h.csrf[i]); err != nil {
			t.Fatal(err)
		}
		d := &device.Device{ID: "dev-" + id, UserID: id, Name: "Note " + id, Mac: "mac-" + id, Account: "acct-" + id, LoginHash: "x", CompanionHash: "y-" + id, BearerHash: "z-" + id}
		if _, err = db.NewInsert().Model(d).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	h.s = Register(srv, nil, blob.NewLocal(filepath.Join(dir, "blobs")), sealer, nil)
	h.s.publish = func(ctx context.Context, userID, docID string, body map[string]any, scopes ...string) (string, error) {
		if len(scopes) != 1 || scopes[0] != "MESSAGE" {
			t.Errorf("scopes = %v", scopes)
		}
		h.sent = append(h.sent, published{userID, docID, body})
		raw, _ := json.Marshal(body)
		_, err := db.NewRaw(`INSERT INTO docs VALUES (?, ?, '', '', '', FALSE, '', '', '', '', '', ?, 1) ON CONFLICT (user_id, doc_id) DO UPDATE SET body = excluded.body`, userID, docID, string(raw)).Exec(ctx)
		return "1-a", err
	}
	h.handler = web.Gzip(srv.Sessions(srv.Mux))
	return h
}

// do sends a request as a web user (user >= 0), a tablet (tablet != ""), or anonymously.
func (h *harness) do(method, target string, body io.Reader, contentType string, user int, tablet string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if user >= 0 {
		r.AddCookie(h.cookies[user])
	}
	if tablet != "" {
		r.Header.Set("Mac", tablet)
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func (h *harness) form(target string, user int, values url.Values) *httptest.ResponseRecorder {
	if values.Get("csrf") == "" {
		values.Set("csrf", h.csrf[user])
	}
	return h.do("POST", target, strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", user, "")
}

func (h *harness) upload(target string, user int, field, name string, raw []byte, fields map[string]string, tablet string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	if user >= 0 {
		mw.WriteField("csrf", h.csrf[user])
	}
	fw, _ := mw.CreateFormFile(field, name)
	fw.Write(raw)
	mw.Close()
	return h.do("POST", target, &buf, mw.FormDataContentType(), user, tablet)
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return m
}

func pngBytes(t *testing.T, w, h int) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUserPowers(t *testing.T) {
	h := setup(t)
	for _, tc := range []struct {
		op, form string
		targets  []string
		enabled  bool
	}{
		{"useinfo", "model=NoteAir2P&tag=FY", []string{"bing", "google", "baidu", "feishuFY"}, true},
		{"useinfo", "tag=GPT", []string{"chatgptGPT"}, false},
		{"useinfo", "tag=NLP", nil, true},
		{"updateUseinfo", "target=google&count=1", []string{"google"}, true},
	} {
		w := h.do("POST", "/api/1/userPowers/"+tc.op, strings.NewReader(tc.form), "application/x-www-form-urlencoded", -1, "mac-alice")
		m := decode(t, w)
		if w.Code != 200 || m["result_code"].(float64) != 0 {
			t.Fatalf("%s %s: %d %v", tc.op, tc.form, w.Code, m)
		}
		var beans []any
		if list, ok := m["data"].([]any); ok {
			beans = list
		} else {
			beans = []any{m["data"]}
		}
		if len(beans) != len(tc.targets) {
			t.Fatalf("%s: %d beans", tc.form, len(beans))
		}
		for i, b := range beans {
			bean := b.(map[string]any)
			if bean["target"] != tc.targets[i] || bean["enable"] != tc.enabled || bean["dayTimes"].(float64) != unlimited || bean["usedDayTimes"].(float64) != 0 || bean["level"].(float64) != 2 {
				t.Errorf("%s bean %v", tc.form, bean)
			}
		}
	}
	// The first translation quota check publishes the engine configs once; so
	// does signing in, for tablets that show their engines before asking.
	if len(h.sent) != 2 || h.sent[0].body["key"] != "bing" || h.sent[0].body["configStatus"] != 1 || h.sent[1].body["configStatus"] != 0 {
		t.Fatalf("published %+v", h.sent)
	}
	h.do("POST", "/api/1/userPowers/useinfo", strings.NewReader("tag=FY"), "application/x-www-form-urlencoded", -1, "mac-alice")
	h.s.devices.SignedIn(t.Context(), "alice")
	if len(h.sent) != 2 {
		t.Fatalf("republished: %d", len(h.sent))
	}
	if h.s.devices.SignedIn(t.Context(), "bob"); len(h.sent) != 4 || h.sent[3].user != "bob" {
		t.Fatalf("not sent at sign-in: %+v", h.sent)
	}
	w := h.do("POST", "/api/1/userPowers/uselimit", strings.NewReader("targets=bing&targets=google"), "application/x-www-form-urlencoded", -1, "mac-alice")
	if data := decode(t, w)["data"].([]any); len(data) != 2 || data[1].(map[string]any)["login"].(float64) != unlimited {
		t.Fatalf("uselimit %v", data)
	}
	if w := h.do("POST", "/api/1/userPowers/useinfo", strings.NewReader("tag=FY"), "application/x-www-form-urlencoded", -1, "mac-nobody"); w.Code != 401 {
		t.Fatalf("anonymous useinfo: %d", w.Code)
	}
}

// decodeConfig reads a cloud config the way tablets do.
func decodeConfig(t *testing.T, s string) string {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw)%36 != 4 {
		t.Fatalf("%d bytes: %v", len(raw), err)
	}
	blocks := map[uint32][]byte{}
	for b := raw[4:]; len(b) > 0; b = b[36:] {
		blocks[binary.LittleEndian.Uint32(b)] = b[4:36]
	}
	var data []byte
	for i := range len(blocks) {
		data = append(data, blocks[uint32(i)]...)
	}
	text := data[48 : len(data)-int(binary.LittleEndian.Uint32(raw))]
	block, err := aes.NewCipher(data[:32])
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCDecrypter(block, data[32:48]).CryptBlocks(text, text)
	return string(text)
}

func TestEncodeConfig(t *testing.T) {
	for n := range 70 {
		content := `{"SecretKey":"` + strings.Repeat("k", n) + `"}`
		if got := decodeConfig(t, encodeConfig(content)); strings.TrimRight(got, " ") != content {
			t.Fatalf("%d: %q", n, got)
		}
	}
}

func TestTranslateDocShape(t *testing.T) {
	id, body := translateDoc("alice", "google", true, "k3y")
	_, again := translateDoc("alice", "google", false, "")
	other, _ := translateDoc("bob", "google", true, "")
	if again["uniqueId"] != id || other == id {
		t.Fatal("doc ids must be stable per user and engine")
	}
	want := map[string]any{"uniqueId": id, "msgType": 4, "msgStatus": 0, "type": 4, "configType": "translate", "key": "google", "configStatus": 1, "active": 1, "content": encodeConfig(`{"AppId":"","SecretKey":"k3y"}`)}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %v", k, body[k], v)
		}
	}
	if _, ok := body["createdAt"].(int64); !ok {
		t.Error("createdAt must be unix ms")
	}
}

func TestDictionarySettings(t *testing.T) {
	h := setup(t)
	if w := h.do("GET", "/settings/dictionary", nil, "", 0, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Translation engines") {
		t.Fatalf("page: %d", w.Code)
	}
	if w := h.form("/settings/dictionary", 0, url.Values{"csrf": {"wrong"}, "bing": {"on"}}); w.Code != 403 {
		t.Fatalf("bad csrf: %d", w.Code)
	}
	if w := h.form("/settings/dictionary", 0, url.Values{"google": {"on"}}); w.Code != 400 {
		t.Fatalf("google without key: %d", w.Code)
	}
	if w := h.form("/settings/dictionary", 0, url.Values{"google": {"on"}, "google_key": {"secret-google-key"}, "onyx_dictionary": {"on"}}); w.Code != 303 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	p, _ := h.s.prefs(context.Background(), "alice")
	if p.TranslateBing || !p.TranslateGoogle || !p.OnyxDictionary || p.GoogleKeyEnc == "" || strings.Contains(p.GoogleKeyEnc, "secret-google-key") {
		t.Fatalf("prefs %+v", p)
	}
	if len(h.sent) != 2 || h.sent[0].body["configStatus"] != 0 || h.sent[1].body["content"] != encodeConfig(`{"AppId":"","SecretKey":"secret-google-key"}`) || h.sent[1].user != "alice" {
		t.Fatalf("published %+v", h.sent)
	}
	if b, _ := h.s.prefs(context.Background(), "bob"); !b.TranslateBing || b.TranslateGoogle || b.OnyxDictionary {
		t.Fatalf("bob changed: %+v", b)
	}
}

func TestServerGoogleKey(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	h.s.googleKey = "server-key"
	// sent returns the Google key published since the last call, "-" for none.
	sent := func() string {
		key := "-"
		for _, p := range h.sent {
			if p.body["key"] == "google" {
				key = p.body["content"].(string)
			}
		}
		h.sent = nil
		return key
	}
	content := func(key string) string { return encodeConfig(`{"AppId":"","SecretKey":"` + key + `"}`) }
	check := func(want string) {
		t.Helper()
		if err := h.s.ensureTranslate(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
		if got := sent(); got != want {
			t.Fatalf("published %s, want %s", got, want)
		}
	}
	save := func(v url.Values, want string) {
		t.Helper()
		if w := h.form("/settings/dictionary", 0, v); w.Code != 303 {
			t.Fatalf("save: %d", w.Code)
		}
		if got := sent(); got != want {
			t.Fatalf("published %s, want %s", got, want)
		}
	}
	check(content("server-key")) // on without asking
	save(url.Values{"bing": {"on"}}, content(""))
	h.s.googleKey = "other"
	check("-") // stays off for who turned it off
	h.s.googleKey = "server-key"
	save(url.Values{"google": {"on"}}, content("server-key"))
	if page := h.do("GET", "/settings/dictionary", nil, "", 0, "").Body.String(); strings.Contains(page, "server-key") || !strings.Contains(page, "Uses this server") {
		t.Fatal("page shows the key, or doesn't mention it")
	}
	check("-")
	h.s.googleKey = "rotated"
	if err := h.s.SyncTranslate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sent(); got != content("rotated") {
		t.Fatalf("on start: %s", got)
	}
	check("-")
	save(url.Values{"google": {"on"}, "google_key": {"own"}}, content("own"))
	h.s.googleKey = "again"
	check("-") // a user's own key wins
	save(url.Values{"google": {"on"}, "google_server_key": {"on"}}, content("again"))
	h.s.googleKey = ""
	check(content(""))
	check("-")
}

func TestDictionaryLookup(t *testing.T) {
	h := setup(t)
	var gotAuth, gotMac string
	onyx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotMac = r.Header.Get("Authorization"), r.Header.Get("Mac")
		w.Write([]byte(`[{"_score":1,"_type":"w","_source":{"word":"tea","html":"<b>tea</b>"}}]`))
	}))
	defer onyx.Close()
	h.s.onyx, _ = url.Parse(onyx.URL)
	h.s.db.Exec(`UPDATE users SET onyx_dictionary = TRUE WHERE id = 'alice'`)
	for _, tc := range []struct{ path, mac, want string }{
		{"/api/dictionary/query?word=tea", "mac-bob", "[]\n"},
		{"/api/dictionary/online/query?word=tea", "mac-bob", `{"html":"","srcTtsItems":[]}` + "\n"},
		{"/api/dictionary/query?word=tea", "", "[]\n"},
		{"/api/dictionary/query?word=tea", "mac-alice", `[{"_score":1,"_type":"w","_source":{"word":"tea","html":"<b>tea</b>"}}]`},
	} {
		if w := h.do("GET", tc.path, nil, "", -1, tc.mac); w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s as %q: %d %s", tc.path, tc.mac, w.Code, w.Body)
		}
	}
	if gotAuth != "" || gotMac != "" {
		t.Fatal("tablet credentials leaked to Onyx")
	}
}

func TestTemplates(t *testing.T) {
	h := setup(t)
	raw := pngBytes(t, 1404, 1872)
	if w := h.upload("/settings/templates", 0, "file", "Lined.png", raw, map[string]string{"action": "upload"}, ""); w.Code != 303 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := h.upload("/settings/templates", 0, "file", "notes.txt", []byte("hello"), map[string]string{"action": "upload"}, ""); w.Code != 400 {
		t.Fatalf("text upload: %d", w.Code)
	}
	if w := h.do("GET", "/settings/templates", nil, "", 0, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Portrait · PNG") {
		t.Fatalf("page: %d", w.Code)
	}
	if w := h.do("GET", "/settings/templates", nil, "", 1, ""); strings.Contains(w.Body.String(), "Lined") {
		t.Fatal("bob sees alice's template")
	}
	list := decode(t, h.do("GET", "/api/1/writeTemplates?limit=10&offset=0", nil, "", -1, "mac-alice"))["data"].([]any)
	if len(list) != 1 {
		t.Fatalf("writeTemplates %v", list)
	}
	tpl := list[0].(map[string]any)
	file := tpl["file"].(map[string]any)
	if tpl["title"] != "Lined" || tpl["dpiW"] != "1404" || tpl["dpiH"] != "1872" || file["minetype"] != "image/png" || file["size"].(float64) != float64(len(raw)) {
		t.Fatalf("template %v", tpl)
	}
	u, _ := url.Parse(file["url"].(string))
	if w := h.do("GET", u.Path, nil, "", -1, ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("download: %d", w.Code)
	}
	for _, mac := range []string{"mac-bob", ""} {
		if l := decode(t, h.do("GET", "/api/1/writeTemplates", nil, "", -1, mac))["data"].([]any); len(l) != 0 {
			t.Fatalf("%q sees %v", mac, l)
		}
	}
	if w := h.do("GET", "/api/v1/boox/template-hub", nil, "", -1, "mac-alice"); w.Code != 200 || !strings.Contains(w.Body.String(), "theme-eink") || !strings.Contains(w.Body.String(), "Lined") {
		t.Fatalf("hub: %d", w.Code)
	}
	id := tpl["id"].(string)
	if w := h.form("/settings/templates", 1, url.Values{"action": {"delete"}, "id": {id}}); w.Code != 404 {
		t.Fatalf("bob delete: %d", w.Code)
	}
	if w := h.form("/settings/templates", 0, url.Values{"action": {"delete"}, "id": {id}}); w.Code != 303 {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := h.do("GET", u.Path, nil, "", -1, ""); w.Code != 404 {
		t.Fatalf("deleted download: %d", w.Code)
	}
}

func TestTemplateHub(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	raw := pngBytes(t, 1404, 1872)
	if w := h.upload("/settings/templates", 0, "file", "Lined.png", raw, map[string]string{"action": "upload"}, ""); w.Code != 303 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := h.upload("/settings/screensavers", 0, "file", "Ridge.png", raw, map[string]string{"action": "upload"}, ""); w.Code != 303 {
		t.Fatalf("screensaver upload: %d %s", w.Code, w.Body)
	}
	expires := map[string]int64{"alice": time.Now().Add(time.Hour).UnixMilli(), "bob": time.Now().Add(-time.Hour).UnixMilli()}
	for id, exp := range expires {
		if _, err := h.s.db.NewUpdate().Table("devices").Set("bearer_hash = ?", device.TokenHash("tok-"+id)).Set("bearer_expires = ?", exp).Where("id = ?", "dev-"+id).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	list := func(authorization string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/v1/boox/template-hub/templates", nil)
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		return w
	}

	// The page loads without credentials on the tablet; the script fetches the list.
	if w := h.do("GET", "/api/v1/boox/template-hub", nil, "", -1, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "templatehub.js") || strings.Contains(w.Body.String(), "Lined") {
		t.Fatalf("anonymous hub: %d", w.Code)
	}
	for _, auth := range []string{"", "Bearer ", "Bearer nope", "Bearer tok-bob"} {
		if w := list(auth); w.Code != 401 {
			t.Fatalf("%q: %d %s", auth, w.Code, w.Body)
		}
	}
	// An authenticated device sees only its own user's templates.
	if _, err := h.s.db.NewUpdate().Table("devices").Set("bearer_expires = ?", expires["alice"]).Where("id = ?", "dev-bob").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if l := decode(t, list("Bearer tok-bob"))["data"].([]any); len(l) != 0 {
		t.Fatalf("bob sees %v", l)
	}
	l := decode(t, list("Bearer tok-alice"))["data"].([]any)
	if len(l) != 1 {
		t.Fatalf("alice sees %v", l)
	}
	item := l[0].(map[string]any)
	lib := item["library"].(map[string]any)
	att := lib["attachments"].([]any)[0].(map[string]any)
	sum := md5.Sum(raw)
	if item["name"] != "Lined" || lib["resourceType"] != "TEMPLATE" || lib["type"] != 2.0 || att["name"] != "Lined.png" ||
		att["md5"] != hex.EncodeToString(sum[:]) || att["size"] != float64(len(raw)) || att["format"] != "png" || att["uniqueId"] != lib["id"] {
		t.Fatalf("item %v", item)
	}
	u, err := url.Parse(att["value"].(string))
	if err != nil || u.Scheme != "https" || u.Host != "floox.test" {
		t.Fatalf("attachment url %v", att["value"])
	}

	// The downloader sends no credentials: the asset's random id is the capability,
	// and it opens templates only.
	if w := h.do("GET", u.Path, nil, "", -1, ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
		t.Fatalf("download: %d", w.Code)
	}
	var screensaver string
	if err := h.s.db.NewSelect().Table("extras_assets").Column("id").Where("kind = 'screensaver'").Scan(ctx, &screensaver); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{screensaver, randomID()} {
		if w := h.do("GET", "/api/v1/boox/files/"+id, nil, "", -1, ""); w.Code != 404 {
			t.Fatalf("%s: %d", id, w.Code)
		}
	}
}

func TestTemplatePassThrough(t *testing.T) {
	h := setup(t)
	onyx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/1/writeTemplates":
			w.Write([]byte(`{"data":[{"id":"onyx1","_id":"5c6b","title":"Onyx grid ","dpiW":1404,"file":{"url":"http://static.onyx.test/grid.png","md5":"97a8","size":17694}},{"_id":"nofile","title":"Broken"}]}`))
		case "/api/v2/boox/resource/layout":
			w.Write([]byte(`{"result_code":0,"data":{"version":7}}`))
		}
	}))
	defer onyx.Close()
	h.s.onyx, _ = url.Parse(onyx.URL)
	if v := decode(t, h.do("GET", "/api/v2/boox/resource/layout", nil, "", -1, "mac-alice"))["data"].(map[string]any)["version"]; v != 0.0 {
		t.Fatalf("local layout %v", v)
	}
	if items := decode(t, h.do("POST", "/api/v2/boox/resource/batchUpdate", strings.NewReader(`{"items":[]}`), "application/json", -1, "mac-alice"))["data"].(map[string]any)["items"].([]any); len(items) != 0 {
		t.Fatalf("local items %v", items)
	}
	if w := h.form("/settings/templates", 0, url.Values{"action": {"onyx"}, "onyx_templates": {"on"}}); w.Code != 303 {
		t.Fatalf("save: %d", w.Code)
	}
	const hub = "/api/v1/boox/template-hub/templates"
	list := h.do("GET", hub, nil, "", -1, "mac-alice").Body.String()
	for _, want := range []string{`"name":"Onyx grid"`, `"id":"5c6b"`, `"value":"https://static.onyx.test/grid.png"`, `"md5":"97a8"`, `"name":"Onyx grid.png"`, "Onyx · 18 KB"} {
		if !strings.Contains(list, want) {
			t.Errorf("no %s in the hub's list %s", want, list)
		}
	}
	if strings.Contains(list, "Broken") || strings.Contains(h.do("GET", hub, nil, "", -1, "mac-bob").Body.String(), "Onyx") {
		t.Error("the hub lists a template without a file, or Onyx's for someone who didn't ask")
	}
	if l := decode(t, h.do("GET", "/api/1/writeTemplates", nil, "", -1, "mac-alice"))["data"].([]any); len(l) != 2 || l[0].(map[string]any)["id"] != "onyx1" {
		t.Fatalf("merged %v", l)
	}
	if v := decode(t, h.do("GET", "/api/v2/boox/resource/layout", nil, "", -1, "mac-alice"))["data"].(map[string]any)["version"]; v != 7.0 {
		t.Fatalf("proxied layout %v", v)
	}
	if l := decode(t, h.do("GET", "/api/1/writeTemplates", nil, "", -1, "mac-bob"))["data"].([]any); len(l) != 0 {
		t.Fatalf("bob merged %v", l)
	}
	onyx.Close()
	if w := h.do("GET", hub, nil, "", -1, "mac-alice"); w.Code != 200 || !strings.Contains(w.Body.String(), "Could not load Onyx's templates.") && !strings.Contains(w.Body.String(), `Onyx\u0027s`) {
		t.Errorf("Onyx down: %d %s", w.Code, w.Body)
	}
}

func TestScreensaverPush(t *testing.T) {
	h := setup(t)
	raw := pngBytes(t, 1404, 1872)
	if w := h.upload("/settings/screensavers", 0, "file", "Ridge line.png", raw, map[string]string{"action": "upload"}, ""); w.Code != 303 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/settings/screensavers", nil, "", 0, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "PNG · 1404×1872") {
		t.Fatalf("page: %d", w.Code)
	}
	if w := h.form("/settings/screensavers", 1, url.Values{"action": {"send"}}); w.Code != 303 || len(h.sent) != 0 {
		t.Fatalf("bob send: %d %d", w.Code, len(h.sent))
	}
	if w := h.form("/settings/screensavers", 0, url.Values{"action": {"send"}}); w.Code != 303 || len(h.sent) != 1 {
		t.Fatalf("send: %d %d", w.Code, len(h.sent))
	}
	doc := h.sent[0]
	if doc.user != "alice" || doc.body["uniqueId"] != doc.id || doc.body["msgType"] != 2 || doc.body["msgStatus"] != 0 || doc.body["contentType"] != "push_screensaver" || doc.body["name"] == "" || doc.body["size"] != int64(len(raw)) {
		t.Fatalf("doc %v", doc.body)
	}
	var product struct {
		ID      string `json:"_id"`
		Title   string
		Storage map[string]map[string]struct{ Key, MD5, Provider string }
	}
	if err := json.Unmarshal([]byte(doc.body["content"].(string)), &product); err != nil {
		t.Fatal(err)
	}
	link := product.Storage["png"]["default"]
	if product.Title != "Ridge line.png" || !strings.HasPrefix(link.Key, "uidalice/screensavers/") || link.Provider != "oss" || len(link.MD5) != 32 {
		t.Fatalf("product %+v", product)
	}
	// The tablet cuts the title at its first dot to name the file.
	if _, body := screensaverDoc(asset{Name: "v1.2 dawn", Format: "jpg"}); !strings.Contains(body["content"].(string), `"title":"v1_2 dawn.jpg"`) {
		t.Fatalf("dotted title %s", body["content"])
	}
	body, err := h.s.devices.Open(context.Background(), "alice", link.Key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(body)
	body.Close()
	if !bytes.Equal(got, raw) {
		t.Fatal("OSS object differs")
	}
}

func TestFAQ(t *testing.T) {
	h := setup(t)
	data := func(path string) any {
		m := decode(t, h.do("GET", path, nil, "", -1, ""))
		var v any
		if err := json.Unmarshal([]byte(m["data"].(string)), &v); err != nil {
			t.Fatalf("%s data: %v", path, err)
		}
		return v
	}
	cats := data("/api/1/faqs/category/list?model=NoteAir2P").([]any)
	first := cats[0].(map[string]any)
	if len(cats) != 6 || first["category"] != "getting-started" || first["name"] != "Getting started" || first["count"].(float64) != 2 {
		t.Fatalf("categories %v", cats)
	}
	page := data("/api/1/faqs?limit=1&page=2&model=x&category=getting-started").(map[string]any)
	results := page["results"].([]any)
	if page["count"].(float64) != 2 || len(results) != 1 || results[0].(map[string]any)["id"] != "sign-in-on-the-web" {
		t.Fatalf("list %v", page)
	}
	if n := data("/api/1/faqs?limit=10&page=0&title=TABLET").(map[string]any)["count"].(float64); n == 0 {
		t.Fatal("title search found nothing")
	}
	detail := data("/api/1/faqs/connect-a-tablet").(map[string]any)
	if detail["title"] != "Connect a tablet" || detail["category"] != "getting-started" || !strings.Contains(detail["description"].(string), "<ol>") {
		t.Fatalf("detail %v", detail)
	}
	if w := h.do("GET", "/api/1/faqs/nope", nil, "", -1, ""); w.Code != 404 {
		t.Fatalf("missing: %d", w.Code)
	}
}

func TestHelpPage(t *testing.T) {
	h := setup(t)
	for path, status := range map[string]int{"/help": 200, "/help/books": 200, "/help/books/sync-progress-to-kosync": 200, "/help/books/connect-a-tablet": 404, "/help/nope": 404} {
		if w := h.do("GET", path, nil, "", 0, ""); w.Code != status {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := h.do("GET", "/help", nil, "", -1, ""); w.Code != 303 {
		t.Fatalf("anonymous help: %d", w.Code)
	}
	if body := h.do("GET", "/help", nil, "", 0, "").Body.String(); !strings.Contains(body, "choose Pair a tablet") {
		t.Fatal("first article missing")
	}
}

func TestBackup(t *testing.T) {
	h := setup(t)
	zip := []byte("PK\x03\x04synthetic backup")
	fields := map[string]string{"name": "Knote", "package": "com.onyx.android.note", "version": "4.1", "md5": "", "deviceMAC": "AA:BB"}
	if w := h.upload("/api/1/appDatas/uploadData", -1, "file", "notes.zip", zip, fields, ""); w.Code != 401 {
		t.Fatalf("anonymous upload: %d", w.Code)
	}
	if w := h.upload("/api/1/appDatas/uploadData", -1, "file", "notes.zip", zip, fields, "mac-alice"); w.Code != 200 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	add := url.Values{"filename": {"b.zip"}, "size": {"3"}, "md5": {"x"}, "url": {""}, "key": {"uidbob/backup/b.zip"}, "version": {"4"}, "deviceMAC": {"aa:bb"}, "deviceName": {"Air"}, "name": {"Knote"}, "package": {"com.onyx.android.note"}}
	if w := h.do("POST", "/api/1/appDatas/add", strings.NewReader(add.Encode()), "application/x-www-form-urlencoded", -1, "mac-alice"); w.Code != 400 {
		t.Fatalf("foreign key accepted: %d", w.Code)
	}
	find := "/api/1/appDatas/findBackupDatas?package=com.onyx.android.note&deviceMAC=AA:BB"
	m := decode(t, h.do("GET", find, nil, "", -1, "mac-alice"))
	data := m["data"].(map[string]any)
	files := data["dataFiles"].([]any)
	f := files[0].(map[string]any)
	if m["result_code"].(float64) != 0 || data["deviceMAC"] != "aa:bb" || len(files) != 1 || f["filename"] != "notes.zip" || f["deviceName"] != "Note alice" || f["size"].(float64) != float64(len(zip)) || f["ossKey"] == "" {
		t.Fatalf("find %v", m)
	}
	body, err := h.s.devices.Open(context.Background(), "alice", f["ossKey"].(string))
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	if bob := decode(t, h.do("GET", find, nil, "", -1, "mac-bob")); bob["data"] != nil {
		t.Fatalf("bob sees %v", bob)
	}
	del := "/api/1/appDatas/" + data["_id"].(string) + "/" + f["_id"].(string)
	if w := h.do("DELETE", del, nil, "", -1, "mac-bob"); w.Code != 404 {
		t.Fatalf("bob delete: %d", w.Code)
	}
	if w := h.do("DELETE", del, nil, "", -1, "mac-alice"); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	if files := decode(t, h.do("GET", find, nil, "", -1, "mac-alice"))["data"].(map[string]any)["dataFiles"].([]any); len(files) != 0 {
		t.Fatalf("after delete %v", files)
	}
}

func TestBackupRetentionAndWeb(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	put := func(name, tablet string) {
		t.Helper()
		if err := h.s.devices.PutObject(ctx, "alice", "uidalice/backup/"+name, "", []byte("zip "+name)); err != nil {
			t.Fatal(err)
		}
		add := url.Values{"filename": {name}, "size": {"2097152"}, "md5": {"x"}, "key": {"uidalice/backup/" + name}, "version": {"4"}, "deviceMAC": {tablet}, "deviceName": {"Old Air"}, "name": {"Knote"}, "package": {"com.onyx.android.note"}}
		if w := h.do("POST", "/api/1/appDatas/add", strings.NewReader(add.Encode()), "application/x-www-form-urlencoded", -1, "mac-alice"); w.Code != 200 {
			t.Fatalf("add %s: %d %s", name, w.Code, w.Body)
		}
	}
	stored := func(name string) bool {
		body, err := h.s.devices.Open(ctx, "alice", "uidalice/backup/"+name)
		if err == nil {
			body.Close()
		}
		return err == nil
	}
	put("shared.zip", "gone")
	for _, name := range []string{"1.zip", "shared.zip", "3.zip", "4.zip", "5.zip"} {
		put(name, "mac-alice")
	}
	list, err := h.s.listBackups(ctx, "alice", time.UTC)
	if err != nil || len(list) != 4 {
		t.Fatalf("each tablet keeps three: %+v %v", list, err)
	}
	if a, b := list[0], list[3]; a.Tablet != "Note alice" || !a.Paired || a.Size != "2.0 MB" || b.Tablet != "Old Air" || b.Paired {
		t.Fatalf("list %+v", list)
	}
	if stored("1.zip") || !stored("3.zip") || !stored("shared.zip") {
		t.Fatal("pruning must delete the dropped backup's file, and only when no other backup uses it")
	}
	// A note is not a backup: pruning one would delete it.
	note := url.Values{"filename": {"n"}, "size": {"1"}, "key": {"uidalice/note/n/point/p"}, "deviceMAC": {"mac-alice"}, "package": {"com.onyx.android.note"}}
	if w := h.do("POST", "/api/1/appDatas/add", strings.NewReader(note.Encode()), "application/x-www-form-urlencoded", -1, "mac-alice"); w.Code != 400 {
		t.Fatalf("note registered as a backup: %d", w.Code)
	}

	target := "/settings/devices/backups/" + list[0].ID
	if w := h.do("GET", target, nil, "", 0, ""); w.Code != 200 || w.Body.String() != "zip 5.zip" || w.Header().Get("Content-Disposition") != "attachment; filename=5.zip" {
		t.Fatalf("download: %d %q %v", w.Code, w.Body, w.Header())
	}
	if w := h.do("GET", target, nil, "", 1, ""); w.Code != 404 {
		t.Fatalf("bob downloads: %d", w.Code)
	}
	if w := h.do("GET", target, nil, "", -1, ""); w.Code == 200 {
		t.Fatal("anonymous download")
	}
	if w := h.form(target, 1, url.Values{}); w.Code != 404 {
		t.Fatalf("bob deletes: %d", w.Code)
	}
	if w := h.form(target, 0, url.Values{"csrf": {"wrong"}}); w.Code != 403 {
		t.Fatalf("delete without CSRF: %d", w.Code)
	}
	if w := h.form(target, 0, url.Values{}); w.Code != 303 || stored("5.zip") {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := h.do("GET", target, nil, "", 0, ""); w.Code != 404 {
		t.Fatalf("deleted backup: %d", w.Code)
	}
}

func TestFixedEndpoints(t *testing.T) {
	h := setup(t)
	for _, tc := range []struct{ path, want string }{
		{"/api/1/calendar/holiday/data?year=2027", `{"data":[],"message":"","result_code":0}` + "\n"},
		{"/api/1/updateLogs/privacy/updatedAt", "1735689600000"},
		{"/api/1/updateLogs/agreement/updatedAt", "1735689600000"},
	} {
		if w := h.do("GET", tc.path, nil, "", -1, ""); w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s: %d %q", tc.path, w.Code, w.Body)
		}
	}
	if w := h.do("GET", "/api/1/updateLogs/other/updatedAt", nil, "", -1, ""); w.Code != 404 {
		t.Fatalf("other: %d", w.Code)
	}
}

func TestStatements(t *testing.T) {
	h := setup(t)
	for path, want := range map[string]string{"/privacy.html": "private Floox server at https://floox.test", "/agreement.html": "Apache License 2.0"} {
		w := h.do("GET", path, nil, "", -1, "")
		body := w.Body.String()
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, want) || !strings.Contains(body, "theme-eink") {
			t.Errorf("%s: %d %q", path, w.Code, body)
		}
	}
}

func TestManual(t *testing.T) {
	h := setup(t)
	m := decode(t, h.do("GET", "/api/1/cloudFiles/download/list?model=NoteAir2P&type=manual&lang=en_US", nil, "", -1, "mac-alice"))
	var list []struct {
		Title, Lang, Model, UpdatedAt string
		File                          struct{ URL, Name string }
	}
	if err := json.Unmarshal([]byte(m["data"].(string)), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Title != "Floox Help" || list[0].Lang != "en_US" || list[0].Model != "NoteAir2P" || list[0].UpdatedAt == "" || list[0].File.Name != "Floox Help.epub" || list[0].File.URL != "https://floox.test"+manualPath {
		t.Fatalf("list %+v", list)
	}
	w := h.do("GET", strings.TrimPrefix(list[0].File.URL, "https://floox.test"), nil, "", -1, "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/epub+zip" {
		t.Fatalf("download: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	raw := w.Body.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	first := zr.File[0]
	if first.Name != "mimetype" || first.Method != zip.Store || len(first.Extra) != 0 || !bytes.HasPrefix(raw[30:], []byte("mimetypeapplication/epub+zip")) {
		t.Fatalf("first entry %q method %d extra %d", first.Name, first.Method, len(first.Extra))
	}
	var all strings.Builder
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		if strings.HasSuffix(f.Name, ".xhtml") || strings.HasSuffix(f.Name, ".opf") || strings.HasSuffix(f.Name, ".xml") {
			d := xml.NewDecoder(bytes.NewReader(b))
			for {
				if _, err := d.Token(); err == io.EOF {
					break
				} else if err != nil {
					t.Fatalf("%s is not well-formed: %v", f.Name, err)
				}
			}
		}
		all.Write(b)
	}
	for _, n := range []string{"META-INF/container.xml", "OEBPS/content.opf", "OEBPS/nav.xhtml"} {
		if !names[n] {
			t.Errorf("missing %s", n)
		}
	}
	text := all.String()
	for _, a := range helpArticles {
		if !strings.Contains(text, template.HTMLEscapeString(a.Title)) {
			t.Errorf("EPUB lacks %q", a.Title)
		}
	}
}

func TestAssetPreviews(t *testing.T) {
	h := setup(t)
	raw := pngBytes(t, 1404, 1872)
	if w := h.upload("/settings/screensavers", 0, "file", "Ridge.png", raw, map[string]string{"action": "upload"}, ""); w.Code != 303 {
		t.Fatalf("upload: %d", w.Code)
	}
	var a asset
	if err := h.s.db.NewSelect().Model(&a).Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	original := "/settings/assets/" + a.ID + "?v=" + a.MD5
	page := h.do("GET", "/settings/screensavers?preview="+a.ID, nil, "", 0, "").Body.String()
	for _, want := range []string{`src="` + original + `&amp;size=small"`, `srcset="` + original + `&amp;size=large 2x"`, `src="` + original + `"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page misses %s", want)
		}
	}
	for size, width := range map[string]int{"": 1404, "&size=small": 304, "&size=large": 608} {
		w := h.do("GET", original+size, nil, "", 0, "")
		cfg, _, err := image.DecodeConfig(w.Body)
		if w.Code != 200 || cfg.Width != width || w.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" || w.Header().Get("ETag") == "" {
			t.Fatalf("%q: %d %dpx %v, %v", size, w.Code, cfg.Width, w.Header(), err)
		}
		if w := h.do("GET", original+size, nil, "", 1, ""); w.Code != 404 {
			t.Fatalf("bob %q: %d", size, w.Code)
		}
	}
	if w := h.do("GET", "/settings/assets/"+a.ID, nil, "", 0, ""); w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("no version: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	kept := filepath.Join(h.s.server.Config.DataDir, "cache", "thumbs", "alice", "*.jpg")
	if files, _ := filepath.Glob(kept); len(files) != 2 {
		t.Fatalf("kept previews %v", files)
	}
	if w := h.form("/settings/screensavers", 0, url.Values{"action": {"delete"}, "id": {a.ID}}); w.Code != 303 {
		t.Fatalf("delete: %d", w.Code)
	}
	if files, _ := filepath.Glob(kept); len(files) != 0 {
		t.Fatalf("previews left after the delete: %v", files)
	}
}
