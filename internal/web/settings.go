package web

import (
	"context"
	"errors"
	"fmt"
	"github.com/depau/floox/internal/auth"
	"github.com/uptrace/bun"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type accountData struct {
	Dex, LastAdmin bool
	Error          string
	Apps           []App
	Shares         []Share
}

// App is an MCP client holding live tokens for the account.
type App struct{ ID, Name string }

// Share is a live public link to a file shared from a tablet.
type Share struct{ ID, Name, Expires string }

// AuthorisedApps, when set by the MCP server, lists the account's apps;
// their Revoke buttons post the app ID to /settings/account/apps.
var AuthorisedApps func(ctx context.Context, userID string) ([]App, error)

func (s *Server) account(w http.ResponseWriter, r *http.Request) { s.accountPage(w, r, 200, "") }
func (s *Server) accountPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	data := accountData{Dex: s.Dex != nil, Error: message}
	var err error
	if data.LastAdmin, err = auth.LastAdmin(r.Context(), s.DB, UserFrom(r.Context())); err != nil {
		http.Error(w, "Could not load account.", 500)
		return
	}
	if AuthorisedApps != nil {
		if data.Apps, err = AuthorisedApps(r.Context(), UserFrom(r.Context()).ID); err != nil {
			http.Error(w, "Could not load account.", 500)
			return
		}
	}
	if s.Shares != nil {
		if data.Shares, err = s.Shares(r.Context(), UserFrom(r.Context()).ID, Location(r)); err != nil {
			http.Error(w, "Could not load account.", 500)
			return
		}
	}
	p := s.Page(r, "Account", "account", data)
	p.Crumbs = []Crumb{{Label: "Account"}, {Label: UserFrom(r.Context()).Name}}
	Render(w, status, "account", p)
}
func (s *Server) saveAppearance(w http.ResponseWriter, r *http.Request) {
	appearance := r.PostForm.Get("appearance")
	if appearance != "" && appearance != "light" && appearance != "dark" {
		http.Error(w, "Unknown appearance.", 400)
		return
	}
	user := UserFrom(r.Context())
	user.Appearance = appearance
	if _, err := s.DB.NewUpdate().Model(user).Column("appearance").WherePK().Exec(r.Context()); err != nil {
		http.Error(w, "Could not save appearance.", 500)
		return
	}
	http.Redirect(w, r, "/settings/account", 303)
}
func (s *Server) saveAccount(w http.ResponseWriter, r *http.Request) {
	if s.Dex == nil {
		http.Error(w, "Your identity provider manages this account.", 403)
		return
	}
	user := UserFrom(r.Context())
	name := strings.TrimSpace(r.PostForm.Get("name"))
	password := r.PostForm.Get("password")
	if err := auth.ValidateUser(user.Email, name); err != nil {
		s.accountPage(w, r, 400, err.Error())
		return
	}
	if password != "" || r.PostForm.Get("current_password") != "" || r.PostForm.Get("confirm") != "" {
		if password != r.PostForm.Get("confirm") {
			s.accountPage(w, r, 400, "The new passwords do not match.")
			return
		}
		if err := auth.ValidatePassword(password); err != nil {
			s.accountPage(w, r, 400, err.Error())
			return
		}
		if err := s.Dex.VerifyPassword(r.Context(), user.Email, r.PostForm.Get("current_password")); err != nil {
			s.accountPage(w, r, 400, err.Error())
			return
		}
	}
	if err := s.Dex.UpdatePassword(r.Context(), user.Email, name, password); err != nil {
		s.accountPage(w, r, 400, err.Error())
		return
	}
	user.Name = name
	user.UpdatedAt = time.Now().UnixMilli()
	if _, err := s.DB.NewUpdate().Model(user).Column("name", "updated_at").WherePK().Exec(r.Context()); err != nil {
		http.Error(w, "Could not save account.", 500)
		return
	}
	if password != "" {
		if _, err := s.DB.NewDelete().Model((*Session)(nil)).Where("user_id = ? AND id_hash <> ?", user.ID, SessionFrom(r.Context()).IDHash).Exec(r.Context()); err != nil {
			http.Error(w, "Could not revoke other sessions.", 500)
			return
		}
	}
	http.Redirect(w, r, "/settings/account", 303)
}

// deleteAccount purges the signed-in account after the email, and in dex
// mode the password, confirm it.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	user := UserFrom(r.Context())
	if !strings.EqualFold(strings.TrimSpace(r.PostForm.Get("email")), user.Email) {
		s.accountPage(w, r, 400, "Type your email to confirm.")
		return
	}
	last, err := auth.LastAdmin(r.Context(), s.DB, user)
	if err != nil {
		http.Error(w, "Could not delete account.", 500)
		return
	}
	if last {
		s.accountPage(w, r, 400, "You are the only admin. Make someone else an admin first.")
		return
	}
	if s.Dex != nil {
		if err = s.Dex.VerifyPassword(r.Context(), user.Email, r.PostForm.Get("current_password")); err != nil {
			s.accountPage(w, r, 400, err.Error())
			return
		}
	}
	if err = auth.Purge(r.Context(), s.DB, s.Blobs, s.Config.DataDir, s.Dex, user); err != nil {
		http.Error(w, "Could not delete account.", 500)
		return
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login", 303)
}

type usersData struct {
	Users                  []auth.User
	Tablets                map[string]int
	Edit                   *auth.User
	New, Dex, ManagedAdmin bool
	Error                  string
	Pager                  Pager
}

func (s *Server) users(w http.ResponseWriter, r *http.Request) { s.usersPage(w, r, 200, "") }
func (s *Server) usersPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	data := usersData{Dex: s.Dex != nil, ManagedAdmin: s.Config.OIDCAdminClaim != "" && s.Dex == nil, Error: message}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	count, err := s.DB.NewSelect().Model(&data.Users).Order("email ASC").Limit(50).Offset(int64(page-1) * 50).ScanAndCount(r.Context())
	if err != nil {
		http.Error(w, "Could not load users.", 500)
		return
	}
	var counts []struct {
		UserID string
		N      int
	}
	if err = s.DB.NewSelect().Table("devices").Column("user_id").ColumnExpr("count(*) AS n").Group("user_id").Scan(r.Context(), &counts); err != nil {
		http.Error(w, "Could not load users.", 500)
		return
	}
	data.Tablets = map[string]int{}
	for _, c := range counts {
		data.Tablets[c.UserID] = c.N
	}
	data.Pager = Pager{Page: page, Pages: int((count + 49) / 50)}
	if data.Pager.Pages == 0 {
		data.Pager.Pages = 1
	}
	if page > 1 {
		data.Pager.PrevURL = fmt.Sprintf("/settings/users?page=%d", page-1)
	}
	if page < data.Pager.Pages {
		data.Pager.NextURL = fmt.Sprintf("/settings/users?page=%d", page+1)
	}
	if id := r.URL.Query().Get("edit"); id != "" {
		data.Edit = new(auth.User)
		if err = s.DB.NewSelect().Model(data.Edit).Where("id = ?", id).Scan(r.Context()); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	if r.URL.Query().Get("new") == "1" {
		data.Edit = &auth.User{}
		data.New = true
	}
	Render(w, status, "users", s.Page(r, "Users", "settings", data))
}
func (s *Server) saveUser(w http.ResponseWriter, r *http.Request) {
	id := r.PostForm.Get("id")
	var u auth.User
	if id != "" {
		if err := s.DB.NewSelect().Model(&u).Where("id = ?", id).Scan(r.Context()); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	if r.PostForm.Get("action") == "delete" {
		if u.ID == "" {
			http.Error(w, "Choose a user.", 400)
			return
		}
		if u.ID == UserFrom(r.Context()).ID {
			s.usersPage(w, r, 400, "You cannot delete your own account.")
			return
		}
		// The target is never the last admin: the caller is an admin too.
		if err := auth.Purge(r.Context(), s.DB, s.Blobs, s.Config.DataDir, s.Dex, &u); err != nil {
			http.Error(w, "Could not delete user.", 500)
			return
		}
		http.Redirect(w, r, "/settings/users", 303)
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostForm.Get("email")))
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if s.Dex == nil {
		name = strings.Split(email, "@")[0]
	}
	if err := auth.ValidateUser(email, name); err != nil {
		s.usersPage(w, r, 400, err.Error())
		return
	}
	admin := r.PostForm.Get("admin") == "on"
	if s.Config.OIDCAdminClaim != "" && s.Dex == nil {
		admin = u.IsAdmin
	}
	if id == "" {
		if s.Dex != nil {
			if err := auth.ValidatePassword(r.PostForm.Get("password")); err != nil {
				s.usersPage(w, r, 400, err.Error())
				return
			}
		}
		created, err := auth.AddUser(r.Context(), s.DB, email, name, admin)
		if err != nil {
			s.usersPage(w, r, 400, "Could not add user. Check that the email is not already listed.")
			return
		}
		if s.Dex != nil {
			if err = s.Dex.CreatePassword(r.Context(), created, r.PostForm.Get("password")); err != nil {
				_, rollback := s.DB.NewDelete().Model(created).WherePK().Exec(r.Context())
				s.usersPage(w, r, 400, errors.Join(err, rollback).Error())
				return
			}
		}
	} else {
		if u.IsAdmin && !admin {
			last, err := auth.LastAdmin(r.Context(), s.DB, &u)
			if err != nil {
				http.Error(w, "Could not save user.", 500)
				return
			}
			if last {
				s.usersPage(w, r, 400, "Keep at least one admin.")
				return
			}
		}
		oldEmail := u.Email
		emailChanged := oldEmail != email
		u.Email = email
		u.Name = name
		u.IsAdmin = admin
		u.UpdatedAt = time.Now().UnixMilli()
		if s.Dex != nil {
			password := r.PostForm.Get("password")
			if password != "" {
				if err := auth.ValidatePassword(password); err != nil {
					s.usersPage(w, r, 400, err.Error())
					return
				}
			}
			if emailChanged {
				// Dex cannot return the stored hash, so the account moves to a
				// new password entry with the same dex UserId.
				if password == "" {
					s.usersPage(w, r, 400, "Set a new password to change the email.")
					return
				}
				if err := s.Dex.ChangeEmail(r.Context(), &u, oldEmail, password); err != nil {
					s.usersPage(w, r, 400, err.Error())
					return
				}
			} else if err := s.Dex.UpdatePassword(r.Context(), email, name, password); err != nil {
				s.usersPage(w, r, 400, err.Error())
				return
			}
		}
		if emailChanged && s.Dex == nil {
			u.OIDCIssuer = ""
			u.OIDCSubject = ""
		}
		if err := s.DB.RunInTx(r.Context(), nil, func(ctx context.Context, tx bun.Tx) error {
			if _, err := tx.NewUpdate().Model(&u).Column("email", "name", "is_admin", "oidc_issuer", "oidc_subject", "updated_at").WherePK().Exec(ctx); err != nil {
				return err
			}
			if emailChanged {
				_, err := tx.NewDelete().Model((*Session)(nil)).Where("user_id = ?", u.ID).Exec(ctx)
				return err
			}
			return nil
		}); err != nil {
			http.Error(w, "Could not save user.", 500)
			return
		}
	}
	http.Redirect(w, r, "/settings/users", 303)
}
