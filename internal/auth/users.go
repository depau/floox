package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/depau/floox/internal/config"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"net/mail"
	"strings"
	"time"
)

type User struct {
	bun.BaseModel `bun:"table:users,alias:u"`
	ID            string `bun:",pk"`
	Email         string
	Name          string
	IsAdmin       bool
	OIDCIssuer    string `bun:",nullzero"`
	OIDCSubject   string `bun:",nullzero"`
	BooxUID       string `bun:",nullzero"`
	UploadTarget  string `bun:",nullzero"`
	Appearance    string // "", "light" or "dark"; "" follows the browser
	CreatedAt     int64
	UpdatedAt     int64
}

func ValidateUser(email, name string) error {
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return errors.New("Enter a valid email address.")
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("Enter a name.")
	}
	return nil
}

func AddUser(ctx context.Context, database bun.IDB, email, name string, admin bool) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	if err := ValidateUser(email, name); err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	u := &User{ID: uuid.Must(uuid.NewV7()).String(), Email: email, Name: name, IsAdmin: admin, CreatedAt: now, UpdatedAt: now}
	_, err := database.NewInsert().Model(u).Exec(ctx)
	return u, err
}

// Bootstrap adds the first admin from the environment while there are no users.
// dex is nil when an external provider manages passwords.
func Bootstrap(ctx context.Context, database *bun.DB, dex *Dex, cfg config.Config) error {
	email, password := cfg.BootstrapAdminEmail, cfg.BootstrapAdminPassword
	if email == "" && password == "" {
		return nil
	}
	count, err := database.NewSelect().Model((*User)(nil)).Count(ctx)
	if err != nil || count != 0 {
		return err
	}
	switch {
	case email == "":
		return errors.New("FLOOX_BOOTSTRAP_ADMIN_PASSWORD needs FLOOX_BOOTSTRAP_ADMIN_EMAIL")
	case password == "" && cfg.AllInOne:
		// The account would have no password, and hosts of this image may offer no command line to set one.
		return errors.New("FLOOX_BOOTSTRAP_ADMIN_EMAIL needs FLOOX_BOOTSTRAP_ADMIN_PASSWORD")
	case password != "" && dex == nil:
		return errors.New("FLOOX_BOOTSTRAP_ADMIN_PASSWORD only works with the bundled dex: your OIDC provider manages passwords")
	case password != "":
		if err := ValidatePassword(password); err != nil {
			return fmt.Errorf("FLOOX_BOOTSTRAP_ADMIN_PASSWORD: %w", err)
		}
	}
	return database.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		u, err := AddUser(ctx, tx, email, strings.Split(email, "@")[0], true)
		if err != nil {
			return fmt.Errorf("FLOOX_BOOTSTRAP_ADMIN_EMAIL: %w", err)
		}
		if password == "" {
			return nil
		}
		// Floox has no users, so an entry dex already has is a leftover, such
		// as from a start that was interrupted right here.
		if err = dex.DeletePassword(ctx, u.Email); err != nil {
			return err
		}
		return dex.CreatePassword(ctx, u, password)
	})
}

var (
	ErrNotAllowed = errors.New("Sign-in failed. This email is not allowed on this server.")
	ErrNoEmail    = errors.New("Sign-in failed. Your identity provider did not send a valid email address.")
	// ErrUnverified and ErrEmailTaken keep one identity from taking over another's account.
	ErrUnverified = errors.New("Sign-in failed. This email already has an account here, but your identity provider doesn't confirm that it is yours: it is not marked as verified there.")
	ErrEmailTaken = errors.New("Sign-in failed. Someone else already uses this email on this server.")
)

// MatchIdentity finds the user an identity signs in as. An external provider
// decides who gets in, so a new identity gets an account; Config's required claim
// narrows that. Bundled dex accounts are made by an admin. An existing account is
// linked by a verified email only, and only while no other identity of the same
// provider holds it: accounts can be made with an unverified email.
func MatchIdentity(ctx context.Context, database *bun.DB, issuer, subject, email, name string, verified, dex bool, adminClaim string, adminValues []string, claims map[string]any) (*User, error) {
	if subject == "" {
		return nil, ErrNotAllowed
	}
	email = strings.ToLower(strings.TrimSpace(email))
	u := new(User)
	err := database.NewSelect().Model(u).Where("oidc_issuer = ? AND oidc_subject = ?", issuer, subject).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		if ValidateUser(email, "-") != nil {
			return nil, ErrNoEmail
		}
		err = database.NewSelect().Model(u).Where("email = ?", email).Scan(ctx)
		switch {
		case errors.Is(err, sql.ErrNoRows) && dex:
			return nil, ErrNotAllowed
		case errors.Is(err, sql.ErrNoRows):
			if u, err = AddUser(ctx, database, email, strings.Split(email, "@")[0], false); err != nil {
				return nil, fmt.Errorf("auth: add user: %w", err)
			}
		case err != nil:
			return nil, err
		case !verified:
			return nil, ErrUnverified
		case u.OIDCSubject != "" && u.OIDCIssuer == issuer:
			return nil, ErrEmailTaken
		}
		u.OIDCIssuer = issuer
		u.OIDCSubject = subject
	} else if err != nil {
		return nil, err
	}
	if !dex {
		u.Name = strings.TrimSpace(name)
		if u.Name == "" {
			u.Name = strings.Split(u.Email, "@")[0]
		}
	}
	if adminClaim != "" && !dex {
		u.IsAdmin = HasAdminValue(claims[adminClaim], adminValues)
	}
	u.UpdatedAt = time.Now().UnixMilli()
	_, err = database.NewUpdate().Model(u).Column("oidc_issuer", "oidc_subject", "name", "is_admin", "updated_at").WherePK().Exec(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: update identity: %w", err)
	}
	return u, nil
}

func HasAdminValue(claim any, allowed []string) bool {
	switch value := claim.(type) {
	case string:
		for _, want := range allowed {
			if value == want {
				return true
			}
		}
	case []any:
		for _, v := range value {
			if s, ok := v.(string); ok && HasAdminValue(s, allowed) {
				return true
			}
		}
	case []string:
		for _, s := range value {
			if HasAdminValue(s, allowed) {
				return true
			}
		}
	}
	return false
}
