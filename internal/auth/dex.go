package auth

import (
	"context"
	"errors"
	api "github.com/dexidp/dex/api/v2"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"time"
)

type Dex struct {
	client api.DexClient
	conn   *grpc.ClientConn
}

func NewDex(address string) (*Dex, error) {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &Dex{client: api.NewDexClient(conn), conn: conn}, nil
}
func (d *Dex) Close() error { return d.conn.Close() }

// Wait returns once dex answers. It opens its web port before this API, so
// sign-in works by then too.
func (d *Dex) Wait(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := d.client.GetVersion(ctx, &api.VersionReq{}, grpc.WaitForReady(true))
	return err
}

var ErrPasswordAccountNotFound = errors.New("Password account not found.")

func ValidatePassword(password string) error {
	if len(password) < 12 || len(password) > 72 {
		return errors.New("Use a password of 12 to 72 bytes.")
	}
	return nil
}
func PasswordHash(password string) ([]byte, error) {
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	return bcrypt.GenerateFromPassword([]byte(password), 10)
}
func (d *Dex) CreatePassword(ctx context.Context, u *User, password string) error {
	hash, err := PasswordHash(password)
	if err != nil {
		return err
	}
	r, err := d.client.CreatePassword(ctx, &api.CreatePasswordReq{Password: &api.Password{Email: u.Email, UserId: u.ID, Username: u.Name, Hash: hash}})
	if err == nil && r.AlreadyExists {
		return errors.New("A password account already exists for this email.")
	}
	return err
}
func (d *Dex) UpdatePassword(ctx context.Context, email, name, password string) error {
	var hash []byte
	var err error
	if password != "" {
		hash, err = PasswordHash(password)
		if err != nil {
			return err
		}
	}
	r, err := d.client.UpdatePassword(ctx, &api.UpdatePasswordReq{Email: email, NewHash: hash, NewUsername: name})
	if err == nil && r.NotFound {
		return ErrPasswordAccountNotFound
	}
	return err
}

func (d *Dex) DeletePassword(ctx context.Context, email string) error {
	_, err := d.client.DeletePassword(ctx, &api.DeletePasswordReq{Email: email})
	return err
}

// ChangeEmail moves a password account to a new email under the same dex
// UserId, so the OIDC subject stays identical. Dex cannot return the stored
// hash, so the caller must supply a new password.
func (d *Dex) ChangeEmail(ctx context.Context, u *User, oldEmail, password string) error {
	if err := d.CreatePassword(ctx, u, password); err != nil {
		return err
	}
	if err := d.DeletePassword(ctx, oldEmail); err != nil {
		d.DeletePassword(ctx, u.Email)
		return err
	}
	return nil
}
func (d *Dex) VerifyPassword(ctx context.Context, email, password string) error {
	r, err := d.client.VerifyPassword(ctx, &api.VerifyPasswordReq{Email: email, Password: password})
	if err != nil {
		return err
	}
	if !r.Verified || r.NotFound {
		return errors.New("Current password is incorrect.")
	}
	return nil
}
