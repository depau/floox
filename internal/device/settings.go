// Devices page under Settings and the tablet API's route wiring.
package device

import (
	"net/http"
	"time"

	"github.com/depau/floox/internal/web"
)

// SettingsData carries the devices page's template data.
type SettingsData struct {
	ServerAddress string
	Code          string
	Devices       []Device
	Edit          *Device
	Error         string
}

// Register wires the devices settings page and the tablet-facing API onto the
// web server. Tablet prefixes and the OSS root claim their routes before the
// browser UI; a request that owns none falls through to 404.
func (s *Service) Register(srv *web.Server) {
	s.server = srv
	srv.Register(web.RailItem{},
		web.Route{Pattern: "/api/", Handler: http.HandlerFunc(s.route)},
		web.Route{Pattern: "/boox-neocloud/", Handler: http.HandlerFunc(s.route)},
		web.Route{Pattern: "/", Handler: http.HandlerFunc(s.ossRoot)},
		web.Route{Pattern: "GET /settings/devices", Handler: srv.Require(http.HandlerFunc(s.page))},
		web.Route{Pattern: "POST /settings/devices", Handler: srv.Require(http.HandlerFunc(s.save))},
	)
}

// route serves tablet requests under the registered prefixes; Owns decides
// between the device API and a 404 for unknown subpaths.
func (s *Service) route(w http.ResponseWriter, r *http.Request) {
	if !s.Owns(r) {
		http.NotFound(w, r)
		return
	}
	s.ServeHTTP(w, r)
}

// ossRoot serves the OSS bucket endpoints, which live at / and /<bucket> and
// are identified by the OSS Authorization header rather than the path.
func (s *Service) ossRoot(w http.ResponseWriter, r *http.Request) {
	if s.Owns(r) {
		s.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (s *Service) page(w http.ResponseWriter, r *http.Request) { s.render(w, r, 200, "") }

func (s *Service) render(w http.ResponseWriter, r *http.Request, status int, message string) {
	user := web.UserFrom(r.Context())
	data := SettingsData{ServerAddress: s.ClusterConfig.PublicURL, Error: message}
	if err := s.DB.NewSelect().Model(&data.Devices).Where("user_id = ?", user.ID).Order("created_at ASC").Scan(r.Context()); err != nil {
		http.Error(w, "Could not load devices.", 500)
		return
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
	if r.URL.Query().Get("code") == "1" {
		code, err := s.IssueCode(r.Context(), user.ID)
		if err != nil {
			http.Error(w, "Could not issue a pairing code.", 500)
			return
		}
		data.Code = code
	}
	p := s.server.Page(r, "Devices", "settings", data)
	p.Crumbs = []web.Crumb{{Label: "Settings", URL: "/settings/account"}, {Label: "Devices"}}
	web.Render(w, status, "devices", p)
}

func (s *Service) save(w http.ResponseWriter, r *http.Request) {
	user := web.UserFrom(r.Context())
	switch r.PostForm.Get("action") {
	case "issue":
		http.Redirect(w, r, "/settings/devices?code=1", 303)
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

// lastSeenFormat renders a device's last activity for list rows.
func lastSeenFormat(ms int64) string { return time.UnixMilli(ms).UTC().Format("Jan 2, 2006") }
