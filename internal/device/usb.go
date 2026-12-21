// The "Pair with a cable" page. The browser does the work over WebUSB:
// internal/web/static/pair-usb.js.
package device

import (
	"net/http"
	"strings"

	"github.com/depau/floox/internal/web"
)

// Insecure reports a server address without encryption.
func (p *Pairing) Insecure() bool { return strings.HasPrefix(p.Server, "http://") }

func (s *Service) usbPage(w http.ResponseWriter, r *http.Request) {
	userID := web.UserFrom(r.Context()).ID
	data := SettingsData{Loc: web.Location(r)}
	var err error
	if data.Pairing, err = s.pairing(r.Context(), userID, r.URL.Query().Get("code")); err == nil {
		data.Devices, err = s.devices(r.Context(), userID)
	}
	if err != nil {
		s.logger().Error("USB pairing page", "error", err)
		http.Error(w, "Could not load the page.", 500)
		return
	}
	page := s.server.Page(r, "Pair with a cable", "settings", data)
	page.Crumbs = []web.Crumb{{Label: "Devices", URL: "/settings/devices"}, {Label: page.Title}}
	web.Render(w, 200, "pair_usb", page)
}
