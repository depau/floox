package web

import (
	"cmp"
	"context"
	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/config"
	"github.com/uptrace/bun"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"time"
)

type Server struct {
	Config   config.Config
	DB       *bun.DB
	Mux      *http.ServeMux
	Dex      *auth.Dex
	Blobs    blob.Store // set by the caller; account purges delete per-user blobs
	OIDC     *auth.OIDC
	Static   string
	MCPURL   string // set by the MCP server; shown in the account menu
	rail     []RailItem
	settings []Setting
	landing  string
	handler  http.Handler

	// Shares, set by the device service, lists the account's live share links;
	// their Stop sharing buttons post the link ID to /settings/account/shares.
	Shares func(ctx context.Context, userID string, loc *time.Location) ([]Share, error)
}

func New(ctx context.Context, cfg config.Config, database *bun.DB, sealer *config.Sealer) (*Server, error) {
	templatesOnce.Do(func() { pages, templatesError = ParseTemplates(assets) })
	if templatesError != nil {
		return nil, templatesError
	}
	oidc, err := auth.NewOIDC(ctx, cfg, database, sealer)
	if err != nil {
		return nil, err
	}
	s := &Server{Config: cfg, DB: database, Mux: http.NewServeMux(), OIDC: oidc, landing: "/settings/account"}
	if cfg.DexMode() {
		s.Dex, err = auth.NewDex(cfg.DexGRPCAddr)
		if err != nil {
			return nil, err
		}
	}
	prefix, handler, err := Static()
	if err != nil {
		s.Close()
		return nil, err
	}
	s.Static = prefix
	s.Mux.Handle("GET /static/", handler)
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	})
	s.Mux.HandleFunc("GET /login", s.login)
	s.Mux.HandleFunc("GET /auth/start", s.OIDC.Start)
	s.Mux.HandleFunc("GET /auth/callback", s.callback)
	s.Mux.Handle("POST /logout", s.Require(http.HandlerFunc(s.logout)))
	s.Mux.Handle("GET /{$}", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, s.landing, 303) })))
	s.Register(RailItem{Key: "settings", Label: "Settings", URL: "/settings"})
	s.Mux.Handle("GET /settings", s.Require(http.HandlerFunc(s.settingsIndex)))
	s.RegisterSetting(Setting{Label: "Users", URL: "/settings/users", Admin: true, Order: 70})
	// Account is reachable both from the account button and as the last settings tab.
	s.RegisterSetting(Setting{Label: "Account", URL: "/settings/account", Order: 80})
	s.Mux.Handle("GET /settings/account", s.Require(http.HandlerFunc(s.account)))
	s.Mux.Handle("POST /settings/account", s.Require(http.HandlerFunc(s.saveAccount)))
	s.Mux.Handle("POST /settings/account/delete", s.Require(http.HandlerFunc(s.deleteAccount)))
	s.Mux.Handle("POST /settings/account/appearance", s.Require(http.HandlerFunc(s.saveAppearance)))
	// The account menu's canonical short link reaches the account settings page.
	s.Mux.Handle("GET /account", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/settings/account", 303) })))
	s.Mux.Handle("GET /settings/users", s.Admin(http.HandlerFunc(s.users)))
	s.Mux.Handle("POST /settings/users", s.Admin(http.HandlerFunc(s.saveUser)))
	if cfg.DexProxyURL != "" {
		target, err := url.Parse(cfg.DexProxyURL)
		if err != nil {
			s.Close()
			return nil, err
		}
		proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
			host := p.In.Host
			p.SetURL(target)
			p.Out.Host = host
			p.SetXForwarded()
		}}
		s.Mux.Handle("/dex/", proxy)
	}
	s.handler = Gzip(s.Sessions(s.Mux))
	return s, nil
}

// Register installs a feature's rail entry and routes during startup. Browser
// handlers should be wrapped with Require or Admin; device APIs use their own auth.
func (s *Server) Register(item RailItem, routes ...Route) {
	if item.Key != "" {
		s.rail = append(s.rail, item)
		order := map[string]int{"library": 0, "notes": 1, "store": 2, "settings": 3}
		slices.SortFunc(s.rail, func(a, b RailItem) int { return order[a.Key] - order[b.Key] })
		if item.Key == "library" {
			s.landing = item.URL
		}
	}
	for _, route := range routes {
		s.Mux.Handle(route.Pattern, route.Handler)
	}
}

// RegisterSetting adds a page to the settings navigation shown on every
// settings page; Admin entries are listed only to administrators.
func (s *Server) RegisterSetting(item Setting) {
	s.settings = append(s.settings, item)
	slices.SortStableFunc(s.settings, func(a, b Setting) int { return a.Order - b.Order })
}

// settingsIndex opens the first settings page the user may see.
func (s *Server) settingsIndex(w http.ResponseWriter, r *http.Request) {
	for _, item := range s.settings {
		if !item.Admin || UserFrom(r.Context()).IsAdmin {
			http.Redirect(w, r, item.URL, 303)
			return
		}
	}
	http.NotFound(w, r)
}

type Route struct {
	Pattern string
	Handler http.Handler
}

func (s *Server) Close() {
	if s.Dex != nil {
		s.Dex.Close()
	}
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) Page(r *http.Request, title, nav string, data any) *Page {
	p := &Page{Title: title, Static: s.Static, Nav: nav, Rail: s.rail, Data: data}
	if session := SessionFrom(r.Context()); session != nil {
		u := session.User
		p.User = &UserView{ID: u.ID, Name: u.Name, Email: u.Email, IsAdmin: u.IsAdmin}
		p.CSRF = session.CSRF
		p.MCPURL = s.MCPURL
		p.Theme = u.Appearance
		if nav == "settings" || nav == "account" {
			// The account page is also a settings tab, so it renders the tab
			// navigation while the account button stays highlighted in the rail.
			for _, item := range s.settings {
				if item.Admin && !u.IsAdmin {
					continue
				}
				item.Current = item.URL == r.URL.Path
				p.Settings = append(p.Settings, item)
			}
			p.Crumbs = []Crumb{{Label: "Settings"}, {Label: title}}
		}
	}
	return p
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	next := auth.LocalPath(r.URL.Query().Get("next"))
	if UserFrom(r.Context()) != nil {
		http.Redirect(w, r, cmp.Or(next, s.landing), 303)
		return
	}
	label := "Sign in"
	if s.Config.OIDCProviderName != "" {
		label += " with " + s.Config.OIDCProviderName
	}
	p := s.Page(r, "Sign in", "", loginData{label, next})
	p.Bare = true
	Render(w, 200, "login", p)
}
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	user, next, err := s.OIDC.Callback(w, r)
	if err != nil {
		p := s.Page(r, "Sign-in failed", "", err.Error())
		p.Bare = true
		Render(w, 403, "login_error", p)
		return
	}
	if err = s.CreateSession(r.Context(), w, user); err != nil {
		http.Error(w, "Could not create session.", 500)
		return
	}
	http.Redirect(w, r, cmp.Or(next, s.landing), 303)
}

type loginData struct{ Label, Next string }
