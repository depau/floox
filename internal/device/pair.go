// Pairing pages: the code's status, the on-tablet steps and the short page
// the tablet's browser opens.
package device

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/depau/floox/internal/companion"
	"github.com/depau/floox/internal/web"
)

// Pairing is a pairing code and how far the tablet got with it.
type Pairing struct {
	Code      string
	State     string // waiting, enrolled, connected or expired
	Opened    bool   // the short page was opened
	ExpiresAt time.Time
	Device    *Device // the tablet, once enrolled
	Server    string  // public base URL
}

// pairing looks a code up. Codes that are unknown, cancelled or owned by
// another user read as expired; an empty userID accepts any owner.
func (s *Service) pairing(ctx context.Context, userID, code string) (*Pairing, error) {
	p := &Pairing{
		Code: normalizeEnrollmentCode(code), State: "expired",
		Server: strings.TrimRight(s.ClusterConfig.PublicURL, "/"),
	}
	row := new(EnrollmentCode)
	query := s.DB.NewSelect().Model(row).Where("code_hash = ?", TokenHash(p.Code))
	if userID != "" {
		query = query.Where("user_id = ?", userID)
	}
	if err := query.Scan(ctx); errors.Is(err, sql.ErrNoRows) {
		return p, nil
	} else if err != nil {
		return nil, err
	}
	p.ExpiresAt, p.Opened = time.UnixMilli(row.ExpiresAt), row.OpenedAt != 0
	if row.UsedAt == 0 {
		if row.ExpiresAt > nowMillis() {
			p.State = "waiting"
		}
		return p, nil
	}
	d := new(Device)
	if err := s.DB.NewSelect().Model(d).Where("id = ?", row.DeviceID).Scan(ctx); errors.Is(err, sql.ErrNoRows) {
		return p, nil // unpaired since
	} else if err != nil {
		return nil, err
	}
	p.Device, p.State = d, "enrolled"
	// Enrolling clears the native token, so one means the tablet signed in since.
	if d.BearerHash != "" {
		p.State = "connected"
	}
	return p, nil
}

// Host is the server address to type: https is what browsers and the app assume.
func (p *Pairing) Host() string     { return strings.TrimPrefix(p.Server, "https://") }
func (p *Pairing) ShortURL() string { return p.Server + "/p/" + p.Code }
func (p *Pairing) StatusURL() string {
	return "/settings/devices/pair/status?code=" + url.QueryEscape(p.Code)
}

// AppLink opens Floox Companion with the server and code filled in.
func (p *Pairing) AppLink() template.URL {
	return template.URL("flooxcompanion://pair?" + url.Values{"server": {p.Server}, "code": {p.Code}}.Encode())
}

// Seconds is the time left before the code expires.
func (p *Pairing) Seconds() int { return max(0, int(time.Until(p.ExpiresAt).Seconds())) }
func (p *Pairing) Minutes() int { return (p.Seconds() + 59) / 60 }
func (p *Pairing) Left() string {
	return fmt.Sprintf("%d min %02d s", p.Seconds()/60, p.Seconds()%60)
}

// startPairing issues a code, or keeps the posted one while it is live: only
// hashes are stored, so the page has to bring the code itself.
func (s *Service) startPairing(w http.ResponseWriter, r *http.Request) {
	userID := web.UserFrom(r.Context()).ID
	p, err := s.pairing(r.Context(), userID, r.PostForm.Get("code"))
	if err == nil && p.State != "waiting" {
		var code string
		if code, err = s.IssueCode(r.Context(), userID); err == nil {
			p, err = s.pairing(r.Context(), userID, code)
		}
	}
	if err != nil {
		s.logger().Error("issue pairing code", "error", err)
		http.Error(w, "Could not issue a pairing code.", 500)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		reply(w, 200, map[string]any{
			"code": p.Code, "expiresAt": p.ExpiresAt.UTC().Format(time.RFC3339),
			"server": p.Server, "shortURL": p.ShortURL(), "statusURL": p.StatusURL(),
		})
		return
	}
	http.Redirect(w, r, "/settings/devices?code="+p.Code, 303)
}

func (s *Service) pairingStatus(w http.ResponseWriter, r *http.Request) {
	p, err := s.pairing(r.Context(), web.UserFrom(r.Context()).ID, r.URL.Query().Get("code"))
	if err != nil {
		s.failure(w, "pairing status", err)
		return
	}
	body := map[string]any{"state": p.State, "opened": p.Opened}
	if p.Device != nil {
		body["device"] = map[string]string{"name": p.Device.Name, "model": p.Device.Model}
	}
	reply(w, 200, body)
}

// pairOnTablet shows the steps to follow on the tablet, then its progress.
func (s *Service) pairOnTablet(w http.ResponseWriter, r *http.Request) {
	userID := web.UserFrom(r.Context()).ID
	data := SettingsData{Loc: web.Location(r)}
	var err error
	if data.Pairing, err = s.pairing(r.Context(), userID, r.URL.Query().Get("code")); err == nil && data.Pairing.State == "connected" {
		data.Devices, err = s.devices(r.Context(), userID)
		slices.Reverse(data.Devices) // the new tablet on top
	}
	if err != nil {
		s.logger().Error("pairing page", "error", err)
		http.Error(w, "Could not load the pairing code.", 500)
		return
	}
	page := s.server.Page(r, "Pair on the tablet", "settings", data)
	page.Crumbs = []web.Crumb{{Label: "Devices", URL: "/settings/devices"}, {Label: page.Title}}
	web.Render(w, 200, "pair_tablet", page)
}

// pairLink is the public page behind the short address. The code is the only
// credential: the page shows nothing that is not derived from it.
func (s *Service) pairLink(w http.ResponseWriter, r *http.Request) {
	p, err := s.pairing(r.Context(), "", r.PathValue("code"))
	if err == nil && p.State == "waiting" && !p.Opened {
		_, err = s.DB.NewUpdate().Model((*EnrollmentCode)(nil)).Set("opened_at = ?", nowMillis()).
			Where("code_hash = ?", TokenHash(p.Code)).Exec(r.Context())
	}
	if err != nil {
		s.logger().Error("pairing link", "error", err)
		http.Error(w, "Could not load the pairing code.", 500)
		return
	}
	status := 200
	if p.State != "waiting" {
		status = 404
	}
	w.Header().Set("Cache-Control", "no-store")
	page := s.server.Page(r, "Pair this tablet", "", struct {
		*Pairing
		Version string
	}{p, companion.KnownVersion()})
	page.User, page.Bare, page.Theme = nil, true, "eink"
	web.Render(w, status, "pair_link", page)
}
