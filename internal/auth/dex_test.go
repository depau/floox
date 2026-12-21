package auth

import (
	"context"
	api "github.com/dexidp/dex/api/v2"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"net"
	"sync"
	"testing"
)

type dexFixture struct {
	api.UnimplementedDexServer
	mu        sync.Mutex
	passwords map[string]*api.Password
}

func (s *dexFixture) CreatePassword(_ context.Context, r *api.CreatePasswordReq) (*api.CreatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passwords == nil {
		s.passwords = map[string]*api.Password{}
	}
	if _, ok := s.passwords[r.Password.Email]; ok {
		return &api.CreatePasswordResp{AlreadyExists: true}, nil
	}
	s.passwords[r.Password.Email] = r.Password
	return &api.CreatePasswordResp{}, nil
}
func (s *dexFixture) UpdatePassword(_ context.Context, r *api.UpdatePasswordReq) (*api.UpdatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.passwords[r.Email]
	if !ok {
		return &api.UpdatePasswordResp{NotFound: true}, nil
	}
	if r.NewHash != nil {
		p.Hash = r.NewHash
	}
	if r.NewUsername != "" {
		p.Username = r.NewUsername
	}
	return &api.UpdatePasswordResp{}, nil
}
func (s *dexFixture) DeletePassword(_ context.Context, r *api.DeletePasswordReq) (*api.DeletePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.passwords, r.Email)
	return &api.DeletePasswordResp{}, nil
}
func (s *dexFixture) VerifyPassword(_ context.Context, r *api.VerifyPasswordReq) (*api.VerifyPasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.passwords[r.Email]
	if !ok {
		return &api.VerifyPasswordResp{NotFound: true}, nil
	}
	return &api.VerifyPasswordResp{Verified: bcrypt.CompareHashAndPassword(p.Hash, []byte(r.Password)) == nil}, nil
}

// account returns the stored password entry for an email, or nil.
func (s *dexFixture) account(email string) *api.Password {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passwords[email]
}
func TestDexPasswordLifecycle(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	fixture := new(dexFixture)
	api.RegisterDexServer(server, fixture)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	dex, err := NewDex(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer dex.Close()
	ctx := t.Context()
	u := &User{ID: "id", Email: "alice@example.test", Name: "Alice"}
	if err = dex.CreatePassword(ctx, u, "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	p := fixture.passwords[u.Email]
	cost, err := bcrypt.Cost(p.Hash)
	correct := p.UserId == u.ID && p.Username == u.Name && p.Email == u.Email
	fixture.mu.Unlock()
	if err != nil || cost != 10 || !correct {
		t.Fatal("wrong dex account or bcrypt cost")
	}
	if err = dex.CreatePassword(ctx, u, "synthetic-password"); err == nil {
		t.Fatal("duplicate account accepted")
	}
	if err = dex.VerifyPassword(ctx, u.Email, "wrong"); err == nil {
		t.Fatal("wrong password accepted")
	}
	if err = dex.VerifyPassword(ctx, u.Email, "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	if err = dex.UpdatePassword(ctx, u.Email, "New Name", ""); err != nil {
		t.Fatal(err)
	}
	if err = dex.VerifyPassword(ctx, u.Email, "synthetic-password"); err != nil {
		t.Fatal("name update changed password")
	}
	if err = dex.UpdatePassword(ctx, u.Email, "New Name", "replacement-password"); err != nil {
		t.Fatal(err)
	}
	if err = dex.VerifyPassword(ctx, u.Email, "synthetic-password"); err == nil {
		t.Fatal("old password accepted")
	}
	if err = dex.VerifyPassword(ctx, u.Email, "replacement-password"); err != nil {
		t.Fatal(err)
	}
	if err = dex.DeletePassword(ctx, u.Email); err != nil {
		t.Fatal(err)
	}
	if err = dex.VerifyPassword(ctx, u.Email, "replacement-password"); err == nil {
		t.Fatal("deleted account accepted")
	}
	if err = dex.UpdatePassword(ctx, u.Email, "Name", ""); err == nil {
		t.Fatal("missing account update accepted")
	}
	for _, bad := range []string{"short", string(make([]byte, 73))} {
		if _, err = PasswordHash(bad); err == nil {
			t.Fatal("invalid password accepted")
		}
	}
}
func TestDexChangeEmail(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	fixture := new(dexFixture)
	api.RegisterDexServer(server, fixture)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	dex, err := NewDex(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer dex.Close()
	ctx := t.Context()
	u := &User{ID: "user-id", Email: "alice@example.test", Name: "Alice"}
	if err = dex.CreatePassword(ctx, u, "synthetic-password"); err != nil {
		t.Fatal(err)
	}
	moved := &User{ID: u.ID, Email: "alice.new@example.test", Name: "Alice"}
	if err = dex.ChangeEmail(ctx, moved, u.Email, "replacement-password"); err != nil {
		t.Fatal(err)
	}
	newAccount := fixture.account(moved.Email)
	if newAccount == nil {
		t.Fatal("new email missing from dex")
	}
	if newAccount.UserId != u.ID || newAccount.Username != moved.Name {
		t.Fatal("dex user id or name changed")
	}
	if fixture.account(u.Email) != nil {
		t.Fatal("old email still in dex")
	}
	if err = dex.VerifyPassword(ctx, moved.Email, "replacement-password"); err != nil {
		t.Fatal("new password rejected")
	}
	if err = dex.VerifyPassword(ctx, moved.Email, "synthetic-password"); err == nil {
		t.Fatal("old password accepted")
	}
	// A create failure (email already in use) must leave dex unchanged.
	other := &User{ID: "other-id", Email: "bob@example.test", Name: "Bob"}
	if err = dex.CreatePassword(ctx, other, "bob-password"); err != nil {
		t.Fatal(err)
	}
	if err = dex.ChangeEmail(ctx, &User{ID: u.ID, Email: other.Email, Name: moved.Name}, moved.Email, "another-password"); err == nil {
		t.Fatal("change to a taken email accepted")
	}
	if fixture.account(other.Email).UserId != "other-id" || fixture.account(moved.Email) == nil {
		t.Fatal("failed change modified dex")
	}
}
