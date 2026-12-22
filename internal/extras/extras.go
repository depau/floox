// Package extras serves the BOOX native extras: translation quotas and
// engine configs, templates, screensavers, help and its FAQ endpoints, notes
// cloud backup, holidays, statement update checks and the optional per-user
// Onyx pass-throughs.
package extras

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/journal"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

// statementUpdatedAt is the fixed privacy and agreement revision (2025-01-01).
const statementUpdatedAt = "1735689600000"

type publishFunc func(ctx context.Context, userID, docID string, body map[string]any, scopes ...string) (string, error)

type Service struct {
	googleKey string // the server's Google Translate key, "" without one
	db        *bun.DB
	server    *web.Server
	devices   *device.Service
	sealer    *config.Sealer
	publish   publishFunc
	onyx      *url.URL
	ai        bool
}

// Register wires the extras' settings pages, help and tablet endpoints.
func Register(srv *web.Server, devices *device.Service, blobs blob.Store, sealer *config.Sealer, j *journal.Journal) *Service {
	if devices == nil {
		devices = &device.Service{DB: srv.DB, Objects: blobs}
	}
	s := &Service{db: srv.DB, server: srv, devices: devices, sealer: sealer, ai: srv.Config.AIBaseURL != "", googleKey: srv.Config.GoogleTranslateKey}
	devices.Backups = s.listBackups
	// Tablets offer only the engines they know about, before asking for any quota.
	devices.SignedIn = func(ctx context.Context, userID string) {
		if err := s.ensureTranslate(ctx, userID); err != nil {
			slog.Error("sending a tablet its translation engines failed", "user", userID, "error", err)
		}
	}
	if j != nil {
		s.publish = j.Publish
	}
	base := srv.Config.OnyxBaseURL
	if base == "" {
		base = config.DefaultOnyxBaseURL
	}
	s.onyx, _ = url.Parse(base)
	page := func(h http.HandlerFunc) http.Handler { return limit(srv.Require(h)) }
	tablet := func(h http.HandlerFunc) http.Handler { return limit(h) }
	srv.RegisterSetting(web.Setting{Label: "Templates", URL: "/settings/templates", Order: 30})
	srv.RegisterSetting(web.Setting{Label: "Screensavers", URL: "/settings/screensavers", Order: 40})
	srv.RegisterSetting(web.Setting{Label: "Dictionary & translation", URL: "/settings/dictionary", Order: 50})
	srv.Register(web.RailItem{},
		web.Route{Pattern: "GET /help", Handler: srv.Require(http.HandlerFunc(s.help))},
		web.Route{Pattern: "GET /help/{category}", Handler: srv.Require(http.HandlerFunc(s.help))},
		web.Route{Pattern: "GET /help/{category}/{slug}", Handler: srv.Require(http.HandlerFunc(s.help))},
		web.Route{Pattern: "GET /settings/dictionary", Handler: page(s.dictionaryPage)},
		web.Route{Pattern: "POST /settings/dictionary", Handler: page(s.saveDictionary)},
		web.Route{Pattern: "GET /settings/templates", Handler: page(s.templatesPage)},
		web.Route{Pattern: "POST /settings/templates", Handler: page(s.saveTemplates)},
		web.Route{Pattern: "GET /settings/screensavers", Handler: page(s.screensaversPage)},
		web.Route{Pattern: "POST /settings/screensavers", Handler: page(s.saveScreensavers)},
		web.Route{Pattern: "GET /settings/assets/{id}", Handler: page(s.assetFile)},
		web.Route{Pattern: "GET /settings/devices/backups/{id}", Handler: page(s.downloadBackup)},
		web.Route{Pattern: "POST /settings/devices/backups/{id}", Handler: page(s.deleteBackup)},

		web.Route{Pattern: "POST /api/1/userPowers/{op}", Handler: tablet(s.userPowers)},
		web.Route{Pattern: "GET /api/dictionary/query", Handler: tablet(s.dictionary)},
		web.Route{Pattern: "GET /api/dictionary/online/query", Handler: tablet(s.dictionary)},
		web.Route{Pattern: "GET /api/1/writeTemplates", Handler: tablet(s.writeTemplates)},
		web.Route{Pattern: "GET /api/v2/boox/resource/layout", Handler: tablet(s.resourceLayout)},
		web.Route{Pattern: "POST /api/v2/boox/resource/batchUpdate", Handler: tablet(s.resourceItems)},
		web.Route{Pattern: "GET /api/v2/boox/user/template/{id}/attachment", Handler: tablet(s.resourceItems)},
		web.Route{Pattern: "GET /api/v1/boox/template-hub", Handler: tablet(s.templateHub)},
		web.Route{Pattern: "GET /api/v1/boox/template-hub/templates", Handler: tablet(s.hubTemplates)},
		web.Route{Pattern: "GET /api/v1/boox/files/{id}", Handler: tablet(s.tabletFile)},
		web.Route{Pattern: "GET /api/1/faqs/category/list", Handler: tablet(s.faqCategories)},
		web.Route{Pattern: "GET /api/1/faqs", Handler: tablet(s.faqList)},
		web.Route{Pattern: "GET /api/1/faqs/{id}", Handler: tablet(s.faqDetail)},
		web.Route{Pattern: "POST /api/1/appDatas/uploadData", Handler: tablet(s.backupUpload)},
		web.Route{Pattern: "POST /api/1/appDatas/add", Handler: tablet(s.backupAdd)},
		web.Route{Pattern: "GET /api/1/appDatas/findBackupDatas", Handler: tablet(s.backupFind)},
		web.Route{Pattern: "DELETE /api/1/appDatas/{app}/{file}", Handler: tablet(s.backupDelete)},
		web.Route{Pattern: "GET /api/1/calendar/holiday/data", Handler: tablet(func(w http.ResponseWriter, r *http.Request) {
			reply(w, 200, map[string]any{"result_code": 0, "message": "", "data": []any{}})
		})},
		web.Route{Pattern: "GET /api/1/updateLogs/{kind}/updatedAt", Handler: tablet(func(w http.ResponseWriter, r *http.Request) {
			if k := r.PathValue("kind"); k != "privacy" && k != "agreement" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(statementUpdatedAt))
		})},
		web.Route{Pattern: "GET /privacy.html", Handler: http.HandlerFunc(s.statement)},
		web.Route{Pattern: "GET /agreement.html", Handler: http.HandlerFunc(s.statement)},
		web.Route{Pattern: "GET /api/1/cloudFiles/download/list", Handler: tablet(s.manualList)},
		web.Route{Pattern: "GET " + manualPath, Handler: http.HandlerFunc(s.manualDownload)},
	)
	return s
}

type statementData struct {
	Privacy, AI bool
	Server      string
}

// statement renders the privacy policy or user agreement the tablet opens in
// a WebView from its send2boox host.
func (s *Service) statement(w http.ResponseWriter, r *http.Request) {
	d := statementData{Privacy: r.URL.Path == "/privacy.html", AI: s.ai, Server: strings.TrimRight(s.server.Config.PublicURL, "/")}
	title := "User agreement"
	if d.Privacy {
		title = "Privacy policy"
	}
	p := s.server.Page(r, title, "", d)
	p.User, p.Bare, p.Theme = nil, true, "eink"
	web.Render(w, 200, "statement", p)
}

// limit caps request bodies before any form parsing.
func limit(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 128<<20)
		h.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func failure(w http.ResponseWriter, status int) {
	reply(w, status, map[string]any{"code": -1, "result_code": -1, "error": http.StatusText(status)})
}

// jsonResponse is the JsonResponse envelope, whose data the client re-parses
// from a string.
func jsonResponse(w http.ResponseWriter, data any) {
	raw, _ := json.Marshal(data)
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": string(raw), "message": ""})
}

type prefs struct {
	bun.BaseModel   `bun:"table:users"`
	ID              string `bun:",pk"`
	OnyxTemplates   bool
	OnyxDictionary  bool
	TranslateBing   bool
	TranslateGoogle bool
	GoogleOff       bool
	GoogleKeyEnc    string
	TranslateSynced bool
}

func (s *Service) prefs(ctx context.Context, userID string) (prefs, error) {
	p := prefs{ID: userID}
	err := s.db.NewSelect().Model(&p).WherePK().Scan(ctx)
	return p, err
}

// tabletUser resolves the calling tablet's Floox user.
func (s *Service) tabletUser(r *http.Request) (userID, deviceID string, ok bool) {
	return s.devices.Authenticate(r)
}

// passThrough forwards a tablet request to Onyx without Floox credentials.
func (s *Service) passThrough(w http.ResponseWriter, r *http.Request) {
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(s.onyx)
		for _, h := range []string{"Authorization", "Cookie", "Mac", "Deviceuniqueid", "X-Onyx-Session-Token", "Forwarded", "X-Forwarded-For"} {
			p.Out.Header.Del(h)
		}
	}}
	proxy.ServeHTTP(w, r)
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func now() int64 { return time.Now().UnixMilli() }

func sizeLabel(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}
