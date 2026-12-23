package extras

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/thumb"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const maxAsset = 64 << 20

type asset struct {
	bun.BaseModel `bun:"table:extras_assets"`
	ID            string `bun:",pk"`
	UserID        string
	Kind          string
	Name          string
	OSSKey        string `bun:"oss_key"`
	Format        string
	ContentType   string
	MD5           string `bun:"md5"`
	Bytes         int64
	Width, Height int
	CreatedAt     int64
}

func (a asset) Meta() string {
	parts := []string{}
	if a.Kind == "template" && a.Width > 0 {
		if a.Width > a.Height {
			parts = append(parts, "Landscape")
		} else {
			parts = append(parts, "Portrait")
		}
	}
	parts = append(parts, strings.ToUpper(a.Format))
	if a.Kind == "screensaver" && a.Width > 0 {
		parts = append(parts, fmt.Sprintf("%d×%d", a.Width, a.Height))
	} else {
		parts = append(parts, sizeLabel(a.Bytes))
	}
	return strings.Join(parts, " · ")
}
func (a asset) Image() bool { return a.Format != "pdf" }

// accepted maps sniffed upload types to formats per asset kind.
var accepted = map[string]map[string]string{
	"template":    {"image/png": "png", "application/pdf": "pdf"},
	"screensaver": {"image/png": "png", "image/jpeg": "jpg"},
}

var errUpload = errors.New("upload")

func (s *Service) store(ctx context.Context, userID, kind, filename string, r io.Reader) error {
	raw, err := io.ReadAll(io.LimitReader(r, maxAsset+1))
	if err != nil {
		return err
	}
	contentType := http.DetectContentType(raw)
	format, ok := accepted[kind][contentType]
	if !ok || len(raw) > maxAsset {
		return errUpload
	}
	a := asset{ID: randomID(), UserID: userID, Kind: kind, Format: format, ContentType: contentType, Bytes: int64(len(raw)), CreatedAt: now()}
	a.Name = strings.TrimSpace(strings.TrimSuffix(path.Base(filename), path.Ext(filename)))
	if a.Name == "" || a.Name == "." || len(a.Name) > 200 {
		a.Name = "Untitled"
	}
	if format != "pdf" {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
			a.Width, a.Height = cfg.Width, cfg.Height
		}
	}
	sum := md5.Sum(raw)
	a.MD5 = hex.EncodeToString(sum[:])
	uid, err := device.EnsureUID(ctx, s.db, userID)
	if err != nil {
		return err
	}
	a.OSSKey = uid + "/" + kind + "s/" + a.ID + "." + format
	if err = s.devices.PutObject(ctx, userID, a.OSSKey, contentType, raw); err != nil {
		return err
	}
	_, err = s.db.NewInsert().Model(&a).Exec(ctx)
	return err
}

type assetsData struct {
	Items         []asset
	Preview       *asset
	Pager         web.Pager
	Total         int
	Size          string
	OnyxTemplates bool
	Hub           bool
	Error         string
}

func (s *Service) assetsPage(w http.ResponseWriter, r *http.Request, kind, title, base string, status int, message string) {
	user := web.UserFrom(r.Context())
	data := assetsData{Error: message}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	count, err := s.db.NewSelect().Model(&data.Items).Where("user_id = ? AND kind = ?", user.ID, kind).
		Order("created_at DESC", "id").Limit(24).Offset(int64(page-1) * 24).ScanAndCount(r.Context())
	if err != nil {
		http.Error(w, "Could not load "+strings.ToLower(title)+".", 500)
		return
	}
	data.Total = int(count)
	var size int64
	if err = s.db.NewSelect().Model((*asset)(nil)).ColumnExpr("coalesce(sum(bytes), 0)").Where("user_id = ? AND kind = ?", user.ID, kind).Scan(r.Context(), &size); err != nil {
		http.Error(w, "Could not load "+strings.ToLower(title)+".", 500)
		return
	}
	data.Size = sizeLabel(size)
	data.Pager = web.Pager{Page: page, Pages: max(int(count+23)/24, 1), URL: base}
	if id := r.URL.Query().Get("preview"); id != "" {
		data.Preview = new(asset)
		if err = s.db.NewSelect().Model(data.Preview).Where("id = ? AND user_id = ? AND kind = ?", id, user.ID, kind).Scan(r.Context()); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	if kind == "template" {
		p, err := s.prefs(r.Context(), user.ID)
		if err != nil {
			http.Error(w, "Could not load settings.", 500)
			return
		}
		data.OnyxTemplates = p.OnyxTemplates
	}
	web.Render(w, status, kind+"s", s.server.Page(r, title, "settings", data))
}

func (s *Service) templatesPage(w http.ResponseWriter, r *http.Request) {
	s.assetsPage(w, r, "template", "Templates", "/settings/templates", 200, "")
}
func (s *Service) screensaversPage(w http.ResponseWriter, r *http.Request) {
	s.assetsPage(w, r, "screensaver", "Screensavers", "/settings/screensavers", 200, "")
}

func (s *Service) saveTemplates(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("action") == "onyx" {
		user := web.UserFrom(r.Context())
		if _, err := s.db.NewUpdate().Model(&prefs{ID: user.ID, OnyxTemplates: r.PostForm.Get("onyx_templates") == "on"}).Column("onyx_templates").WherePK().Exec(r.Context()); err != nil {
			http.Error(w, "Could not save settings.", 500)
			return
		}
		http.Redirect(w, r, "/settings/templates", 303)
		return
	}
	s.saveAssets(w, r, "template", "Templates", "/settings/templates", "Upload a PNG or PDF file.")
}
func (s *Service) saveScreensavers(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("action") == "send" {
		if err := s.pushScreensavers(r.Context(), web.UserFrom(r.Context()).ID); err != nil {
			s.assetsPage(w, r, "screensaver", "Screensavers", "/settings/screensavers", 503, "Could not send to the tablets.")
			return
		}
		http.Redirect(w, r, "/settings/screensavers", 303)
		return
	}
	s.saveAssets(w, r, "screensaver", "Screensavers", "/settings/screensavers", "Upload PNG or JPEG images.")
}

func (s *Service) saveAssets(w http.ResponseWriter, r *http.Request, kind, title, base, invalid string) {
	user := web.UserFrom(r.Context())
	switch r.PostForm.Get("action") {
	case "upload":
		var files []string
		if r.MultipartForm != nil {
			for _, f := range r.MultipartForm.File["file"] {
				files = append(files, f.Filename)
				file, err := f.Open()
				if err == nil {
					err = s.store(r.Context(), user.ID, kind, f.Filename, file)
					file.Close()
				}
				if errors.Is(err, errUpload) {
					s.assetsPage(w, r, kind, title, base, 400, invalid)
					return
				}
				if err != nil {
					s.assetsPage(w, r, kind, title, base, 500, "Could not save "+f.Filename+".")
					return
				}
			}
		}
		if len(files) == 0 {
			s.assetsPage(w, r, kind, title, base, 400, invalid)
			return
		}
	case "delete":
		var a asset
		if err := s.db.NewSelect().Model(&a).Where("id = ? AND user_id = ? AND kind = ?", r.PostForm.Get("id"), user.ID, kind).Scan(r.Context()); err != nil {
			http.NotFound(w, r)
			return
		}
		if err := s.devices.Delete(r.Context(), user.ID, a.OSSKey); err != nil {
			http.Error(w, "Could not delete.", 500)
			return
		}
		if _, err := s.db.NewDelete().Model(&a).WherePK().Exec(r.Context()); err != nil {
			http.Error(w, "Could not delete.", 500)
			return
		}
		if err := thumb.Delete(r.Context(), s.server.Config.DataDir, user.ID, a.MD5); err != nil {
			slog.Warn("could not delete a preview", "error", err)
		}
	default:
		http.Error(w, "Choose an action.", 400)
		return
	}
	http.Redirect(w, r, base, 303)
}

func (s *Service) serveAsset(w http.ResponseWriter, r *http.Request, a asset) {
	body, err := s.devices.Open(r.Context(), a.UserID, a.OSSKey)
	if err != nil {
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", a.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(a.Bytes, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, body)
}

func (s *Service) assetFile(w http.ResponseWriter, r *http.Request) {
	var a asset
	if err := s.db.NewSelect().Model(&a).Where("id = ? AND user_id = ?", r.PathValue("id"), web.UserFrom(r.Context()).ID).Scan(r.Context()); err != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("size") != "" && a.Image() {
		thumb.Serve(w, r, s.server.Config.DataDir, thumb.Image{UserID: a.UserID, Version: a.MD5, ContentType: a.ContentType,
			Open: func(ctx context.Context) (io.ReadCloser, error) { return s.devices.Open(ctx, a.UserID, a.OSSKey) }})
		return
	}
	// Browser downloads may 302 to a presigned URL; the tablet's own file
	// endpoint below never redirects, because its OSS SDK follows none.
	if s.server != nil && s.server.Config.S3DownloadsRedirect && s.devices != nil {
		if url, ok, err := s.devices.PresignObject(r.Context(), a.UserID, a.OSSKey, a.ContentType, "", 15*time.Minute); err != nil {
			http.Error(w, "Could not load the file.", 500)
			return
		} else if ok {
			// Reusing the signed URL while it works lets the browser reuse the file.
			w.Header().Set("Cache-Control", "private, max-age=600")
			w.Header().Add("Vary", "Cookie")
			http.Redirect(w, r, url, http.StatusFound)
			return
		}
	}
	if thumb.NotModified(w, r, a.MD5, "") {
		return
	}
	s.serveAsset(w, r, a)
}

// tabletFile serves template downloads; the random asset id is the capability,
// since the notes app's downloader sends no account header (it adds only Basic
// credentials, which template downloads never set).
func (s *Service) tabletFile(w http.ResponseWriter, r *http.Request) {
	var a asset
	if err := s.db.NewSelect().Model(&a).Where("id = ? AND kind = 'template'", r.PathValue("id")).Scan(r.Context()); err != nil {
		http.NotFound(w, r)
		return
	}
	s.serveAsset(w, r, a)
}

// pushScreensavers publishes one push_screensaver MESSAGE per image; the
// tablet downloads each through OSS by its key.
func (s *Service) pushScreensavers(ctx context.Context, userID string) error {
	if s.publish == nil {
		return errNoSync
	}
	var items []asset
	if err := s.db.NewSelect().Model(&items).Where("user_id = ? AND kind = 'screensaver'", userID).Order("created_at").Scan(ctx); err != nil {
		return err
	}
	for _, a := range items {
		id, body := screensaverDoc(a)
		if _, err := s.publish(ctx, userID, id, body, "MESSAGE"); err != nil {
			return err
		}
	}
	return nil
}

// screensaverDoc builds the message; the tablet names the downloaded file
// after the Product title, cut at its first dot, plus the title's extension,
// so the title is the name without dots followed by the format.
func screensaverDoc(a asset) (string, map[string]any) {
	id := uuid.Must(uuid.NewV7()).String()
	file := strings.ReplaceAll(a.Name, ".", "_") + "." + a.Format
	ts := now()
	product, _ := json.Marshal(map[string]any{"_id": a.ID, "title": file, "createdAt": a.CreatedAt, "updatedAt": a.CreatedAt,
		"storage": map[string]any{a.Format: map[string]any{"default": map[string]any{
			"key": a.OSSKey, "md5": a.MD5, "size": a.Bytes, "displayName": file, "provider": "oss", "url": ""}}}})
	return id, map[string]any{"uniqueId": id, "msgType": 2, "msgStatus": 0,
		"contentType": "push_screensaver", "name": file, "size": a.Bytes, "content": string(product), "createdAt": ts}
}

// writeTemplates lists the user's templates for the notes app, plus Onyx's
// when the user enabled the pass-through.
func (s *Service) writeTemplates(w http.ResponseWriter, r *http.Request) {
	data := []any{}
	userID, _, ok := s.tabletUser(r)
	if !ok {
		reply(w, 200, map[string]any{"data": data})
		return
	}
	q := r.URL.Query()
	var items []asset
	query := s.db.NewSelect().Model(&items).Where("user_id = ? AND kind = 'template'", userID).Order("created_at DESC", "id")
	if title := strings.TrimSpace(q.Get("title")); title != "" {
		query = query.Where("LOWER(name) LIKE ?", "%"+strings.ToLower(title)+"%")
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		query = query.Limit(int64(min(n, 200)))
	}
	if n, err := strconv.Atoi(q.Get("offset")); err == nil && n > 0 {
		query = query.Offset(int64(n))
	}
	if err := query.Scan(r.Context()); err != nil {
		failure(w, 503)
		return
	}
	for _, a := range items {
		data = append(data, map[string]any{"id": a.ID, "title": a.Name, "dpiW": dim(a.Width), "dpiH": dim(a.Height),
			"createdAt": a.CreatedAt, "updatedAt": a.CreatedAt,
			"file": map[string]any{"url": s.server.Config.PublicURL + "/api/v1/boox/files/" + a.ID, "md5": a.MD5, "minetype": a.ContentType, "size": a.Bytes}})
	}
	if p, err := s.prefs(r.Context(), userID); err == nil && p.OnyxTemplates {
		var onyx []any
		if err := s.onyxTemplates(r.Context(), r.URL.RawQuery, &onyx); err != nil {
			slog.Warn("Onyx's templates are unavailable", "error", err)
		}
		data = append(data, onyx...)
	}
	reply(w, 200, map[string]any{"data": data})
}

func dim(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// onyxTemplates decodes Onyx's public templates into out. Its newer hub lists
// more, but gives their files only to Onyx accounts.
func (s *Service) onyxTemplates(ctx context.Context, rawQuery string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	u := s.onyx.JoinPath("/api/1/writeTemplates")
	u.RawQuery = rawQuery
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered %s", u.Host, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&struct{ Data any }{out})
}

// onyxTemplate is one of Onyx's public templates.
type onyxTemplate struct {
	ID    string `json:"_id"`
	Title string
	File  struct {
		URL, MD5 string
		Size     int64
	}
}

// hubItem describes a template to the Template Hub page's script.
func hubItem(id, name, format, file, md5 string, size int64, preview, meta string) map[string]any {
	title := []map[string]string{{"locale": "en", "value": name}}
	// Type 2 is a paper template; the app imports only TEMPLATE libraries of
	// type 2 or 3. The attachment name is the downloaded file's name, and the
	// md5 is checked after the download.
	return map[string]any{"name": name, "meta": meta, "preview": preview, "format": format,
		"library": map[string]any{"id": id, "name": name, "type": 2, "resourceType": "TEMPLATE", "version": 1, "groupName": title,
			"attachments": []any{map[string]any{"uniqueId": id, "name": strings.ReplaceAll(name, "/", "-") + "." + format, "format": format,
				"value": file, "md5": md5, "size": size, "displayName": title}}}}
}

func (s *Service) onyxTemplatesOn(r *http.Request) bool {
	userID, _, ok := s.tabletUser(r)
	if !ok {
		return false
	}
	p, err := s.prefs(r.Context(), userID)
	return err == nil && p.OnyxTemplates
}

// resourceLayout and resourceItems answer the material centre; Floox has no
// library resources of its own.
func (s *Service) resourceLayout(w http.ResponseWriter, r *http.Request) {
	if s.onyxTemplatesOn(r) {
		s.passThrough(w, r)
		return
	}
	reply(w, 200, map[string]any{"result_code": 0, "data": map[string]any{"version": 0}})
}
func (s *Service) resourceItems(w http.ResponseWriter, r *http.Request) {
	if s.onyxTemplatesOn(r) {
		s.passThrough(w, r)
		return
	}
	reply(w, 200, map[string]any{"result_code": 0, "data": map[string]any{"items": []any{}}})
}

// hubTemplates lists the user's templates, and Onyx's when the user wants
// them, for the Template Hub page's script, each with the notes app's LibraryBean payload for native.downloadLibrary.
// The page loads without credentials, so the script sends the bearer it reads
// from native.getHeaders().
func (s *Service) hubTemplates(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	var items []asset
	if err := s.db.NewSelect().Model(&items).Where("user_id = ? AND kind = 'template'", userID).Order("created_at DESC", "id").Limit(200).Scan(r.Context()); err != nil {
		failure(w, 503)
		return
	}
	data := make([]any, 0, len(items))
	for _, a := range items {
		file := s.server.Config.PublicURL + "/api/v1/boox/files/" + a.ID
		preview := ""
		if a.Image() {
			preview = file
		}
		data = append(data, hubItem(a.ID, a.Name, a.Format, file, a.MD5, a.Bytes, preview, a.Meta()))
	}
	answer := map[string]any{}
	if p, err := s.prefs(r.Context(), userID); err == nil && p.OnyxTemplates {
		var onyx []onyxTemplate
		if err := s.onyxTemplates(r.Context(), "", &onyx); err != nil {
			slog.Warn("Onyx's templates are unavailable", "error", err)
			answer["error"] = "Could not load Onyx's templates."
		}
		for _, t := range onyx {
			// The files are served over HTTPS too, which the page needs for the previews.
			file := strings.Replace(t.File.URL, "http://", "https://", 1)
			format := strings.TrimPrefix(path.Ext(file), ".")
			if t.ID == "" || t.File.MD5 == "" || format != "png" {
				continue
			}
			data = append(data, hubItem(t.ID, strings.TrimSpace(t.Title), format, file, t.File.MD5, t.File.Size, file, "Onyx · "+sizeLabel(t.File.Size)))
		}
	}
	answer["data"] = data
	reply(w, 200, answer)
}

// templateHub is the notes app's Template Hub page, shown on the tablet.
func (s *Service) templateHub(w http.ResponseWriter, r *http.Request) {
	data := assetsData{Hub: true}
	if userID, _, ok := s.tabletUser(r); ok {
		if err := s.db.NewSelect().Model(&data.Items).Where("user_id = ? AND kind = 'template'", userID).Order("created_at DESC", "id").Limit(200).Scan(r.Context()); err != nil {
			http.Error(w, "Could not load templates.", 500)
			return
		}
	}
	p := s.server.Page(r, "Template Hub", "", data)
	p.User, p.Bare, p.Theme = nil, true, "eink"
	web.Render(w, 200, "templates", p)
}
