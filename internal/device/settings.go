// Devices page under Settings and the tablet API's route wiring.
package device

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/depau/floox/internal/web"
)

// SettingsData carries the devices page's template data.
type SettingsData struct {
	Pairing *Pairing
	Devices []Device
	Edit    *Device
	Error   string
	Loc     *time.Location // the browser's zone, for Paired and LastSync
	Backups []Backup
}

// Backup is a notes backup a tablet stored, as listed on the Devices page.
type Backup struct {
	ID, Tablet, Taken, Size string
	Paired                  bool // the tablet is still paired
}

// Register wires the devices settings page and the tablet-facing API onto the
// web server. Tablet prefixes and the OSS root claim their routes before the
// browser UI; a request that owns none falls through to 404.
func (s *Service) Register(srv *web.Server) {
	s.server = srv
	srv.Shares = s.shares
	srv.RegisterSetting(web.Setting{Label: "Devices", URL: "/settings/devices", Order: 10})
	srv.Register(web.RailItem{},
		web.Route{Pattern: "/api/", Handler: http.HandlerFunc(s.route)},
		web.Route{Pattern: "/boox-neocloud/", Handler: http.HandlerFunc(s.route)},
		web.Route{Pattern: "/", Handler: http.HandlerFunc(s.ossRoot)},
		web.Route{Pattern: "GET /settings/devices", Handler: srv.Require(http.HandlerFunc(s.page))},
		web.Route{Pattern: "POST /settings/devices", Handler: srv.Require(http.HandlerFunc(s.save))},
		web.Route{Pattern: "POST /settings/devices/pair", Handler: srv.Require(http.HandlerFunc(s.startPairing))},
		web.Route{Pattern: "GET /settings/devices/pair/status", Handler: srv.Require(http.HandlerFunc(s.pairingStatus))},
		web.Route{Pattern: "GET /settings/devices/pair/tablet", Handler: srv.Require(http.HandlerFunc(s.pairOnTablet))},
		web.Route{Pattern: "GET /settings/devices/pair/usb", Handler: srv.Require(http.HandlerFunc(s.usbPage))},
		web.Route{Pattern: "GET /p/{code}", Handler: http.HandlerFunc(s.pairLink)},
		web.Route{Pattern: "GET /s/{token}", Handler: http.HandlerFunc(s.sharedFile)},
		web.Route{Pattern: "POST /settings/account/shares", Handler: srv.Require(http.HandlerFunc(s.stopSharing))},
	)
}

// route serves tablet requests under the registered prefixes; Owns decides
// between the device API and a 404 for unknown subpaths.
func (s *Service) route(w http.ResponseWriter, r *http.Request) {
	if !s.Owns(r) {
		// A native request Floox doesn't serve; logged so missing endpoints show up.
		s.logger().Warn("unknown tablet endpoint", "method", r.Method, "path", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/boox-neocloud") {
		s.ServeHTTP(w, r) // WebSocket upgrade needs the raw writer.
		return
	}
	s.ServeLogged(w, r)
}

// ServeLogged serves a tablet request, logging failures, and every request
// at debug level (FLOOX_LOG_LEVEL=debug).
func (s *Service) ServeLogged(w http.ResponseWriter, r *http.Request) {
	sw := &statusWriter{ResponseWriter: w, status: 200}
	start := time.Now()
	s.ServeHTTP(sw, r)
	level := slog.LevelDebug
	if sw.status >= 400 {
		level = slog.LevelWarn
	}
	// Presigned OSS URLs carry the tablet's temporary credentials.
	query := r.URL.RawQuery
	if q := r.URL.Query(); q.Has("Signature") {
		for _, k := range []string{"Signature", "security-token", "OSSAccessKeyId"} {
			q.Set(k, "redacted")
		}
		query = q.Encode()
	}
	s.logger().Log(r.Context(), level, "tablet request", "method", r.Method, "path", r.URL.Path, "query", query, "status", sw.status, "ms", time.Since(start).Milliseconds())
}

// statusWriter records the status so failed tablet requests can be logged
// with their path.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int)        { w.status = code; w.ResponseWriter.WriteHeader(code) }
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ossRoot serves the OSS bucket endpoints, which live at / and /<bucket> and
// are identified by the OSS Authorization header rather than the path.
func (s *Service) ossRoot(w http.ResponseWriter, r *http.Request) {
	if s.Owns(r) {
		s.ServeLogged(w, r)
		return
	}
	http.NotFound(w, r)
}

func (s *Service) page(w http.ResponseWriter, r *http.Request) { s.render(w, r, 200, "") }

func (s *Service) devices(ctx context.Context, userID string) (list []Device, err error) {
	err = s.DB.NewSelect().Model(&list).Where("user_id = ?", userID).Order("created_at ASC").Scan(ctx)
	return list, err
}

func (s *Service) render(w http.ResponseWriter, r *http.Request, status int, message string) {
	user := web.UserFrom(r.Context())
	data := SettingsData{Error: message, Loc: web.Location(r)}
	var err error
	if data.Devices, err = s.devices(r.Context(), user.ID); err != nil {
		http.Error(w, "Could not load devices.", 500)
		return
	}
	if s.Backups != nil {
		if data.Backups, err = s.Backups(r.Context(), user.ID, data.Loc); err != nil {
			http.Error(w, "Could not load backups.", 500)
			return
		}
	}
	if edit := r.URL.Query().Get("edit"); edit != "" {
		for i := range data.Devices {
			if data.Devices[i].ID == edit {
				data.Edit = &data.Devices[i]
				break
			}
		}
		if data.Edit == nil {
			http.NotFound(w, r)
			return
		}
	}
	if code := r.URL.Query().Get("code"); code != "" {
		p, err := s.pairing(r.Context(), user.ID, code)
		if err != nil {
			http.Error(w, "Could not load the pairing code.", 500)
			return
		}
		switch p.State {
		case "waiting":
			data.Pairing = p
		case "expired":
			data.Error = "This pairing code has expired. Choose Pair a tablet to get a new one."
		default:
			http.Redirect(w, r, "/settings/devices/pair/tablet?code="+p.Code, 303)
			return
		}
	}
	web.Render(w, status, "devices", s.server.Page(r, "Devices", "settings", data))
}

func (s *Service) save(w http.ResponseWriter, r *http.Request) {
	user := web.UserFrom(r.Context())
	switch r.PostForm.Get("action") {
	case "cancel":
		if _, err := s.DB.NewDelete().Model((*EnrollmentCode)(nil)).Where("user_id = ? AND used_at IS NULL", user.ID).Exec(r.Context()); err != nil {
			s.render(w, r, 500, "Could not cancel the code.")
			return
		}
		http.Redirect(w, r, "/settings/devices", 303)
		return
	case "delete":
		id := r.PostForm.Get("id")
		if _, err := s.DB.NewDelete().Model((*Device)(nil)).Where("id = ? AND user_id = ?", id, user.ID).Exec(r.Context()); err != nil {
			s.render(w, r, 500, "Could not remove the device.")
			return
		}
		http.Redirect(w, r, "/settings/devices", 303)
		return
	case "save":
		id := r.PostForm.Get("id")
		name := r.PostForm.Get("name")
		if name == "" || len(name) > 100 {
			s.render(w, r, 400, "Enter a name of up to 100 characters.")
			return
		}
		if _, err := s.DB.NewUpdate().Model((*Device)(nil)).Set("name = ?", name).Where("id = ? AND user_id = ?", id, user.ID).Exec(r.Context()); err != nil {
			s.render(w, r, 500, "Could not save the device.")
			return
		}
		http.Redirect(w, r, "/settings/devices", 303)
		return
	}
	http.Error(w, "Choose an action.", 400)
}

// Paired is the pairing date shown in the device row, in loc.
func (d Device) Paired(loc *time.Location) string {
	return time.UnixMilli(d.CreatedAt).In(loc).Format("2 Jan 2006")
}

// LastSync is the device's last contact in loc, empty when it never synced.
func (d Device) LastSync(loc *time.Location) string {
	if d.LastSeenAt == 0 {
		return ""
	}
	return time.UnixMilli(d.LastSeenAt).In(loc).Format("2 Jan, 15:04")
}

// Recency labels the row's status tag: "In sync" within the last hour.
func (d Device) Recency() string {
	if d.LastSeenAt == 0 {
		return "Never synced"
	}
	since := time.Since(time.UnixMilli(d.LastSeenAt))
	switch days := int(since.Hours() / 24); {
	case since < time.Hour:
		return "In sync"
	case days == 0:
		return "Today"
	case days == 1:
		return "Yesterday"
	default:
		return fmt.Sprintf("%d days ago", days)
	}
}
