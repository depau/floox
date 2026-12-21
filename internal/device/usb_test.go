package device

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/web"
)

// The page warns about HTTP servers only, and hands the script a code only while it is live.
func TestUSBPage(t *testing.T) {
	ctx := context.Background()
	for _, server := range []string{"https://floox.test", "http://floox.test"} {
		s := &Service{DB: dbtest.Open(t)}
		s.ClusterConfig.PublicURL = server
		srv := &web.Server{DB: s.DB, Config: config.Config{PublicURL: server}, Mux: http.NewServeMux()}
		s.Register(srv)
		user, err := auth.AddUser(ctx, s.DB, "reader@floox.test", "Reader", false)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err = srv.CreateSession(ctx, rec, user); err != nil {
			t.Fatal(err)
		}
		live, err := s.IssueCode(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		for code, want := range map[string]string{live: live, "ABCD2345": ""} {
			r := httptest.NewRequest("GET", "/settings/devices/pair/usb?code="+code, nil)
			r.AddCookie(rec.Result().Cookies()[0])
			w := httptest.NewRecorder()
			srv.Sessions(srv.Mux).ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, `data-code="`+want+`"`) {
				t.Fatalf("%s code %q: %d, want data-code %q", server, code, w.Code, want)
			}
			if got := strings.Contains(body, "This server uses HTTP."); got != strings.HasPrefix(server, "http:") {
				t.Fatalf("%s: HTTP warning shown: %v", server, got)
			}
		}
	}
}
