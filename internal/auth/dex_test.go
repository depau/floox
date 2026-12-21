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
	mu       sync.Mutex
	password *api.Password
}

func (s *dexFixture) CreatePassword(_ context.Context, r *api.CreatePasswordReq) (*api.CreatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password != nil {
		return &api.CreatePasswordResp{AlreadyExists: true}, nil
	}
	s.password = r.Password
	return &api.CreatePasswordResp{}, nil
}
func (s *dexFixture) UpdatePassword(_ context.Context, r *api.UpdatePasswordReq) (*api.UpdatePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password == nil {
		return &api.UpdatePasswordResp{NotFound: true}, nil
	}
	if r.NewHash != nil {
		s.password.Hash = r.NewHash
	}
	if r.NewUsername != "" {
		s.password.Username = r.NewUsername
	}
	return &api.UpdatePasswordResp{}, nil
}
func (s *dexFixture) DeletePassword(context.Context, *api.DeletePasswordReq) (*api.DeletePasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password = nil
	return &api.DeletePasswordResp{}, nil
}
func (s *dexFixture) VerifyPassword(_ context.Context, r *api.VerifyPasswordReq) (*api.VerifyPasswordResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password == nil {
		return &api.VerifyPasswordResp{NotFound: true}, nil
	}
	return &api.VerifyPasswordResp{Verified: bcrypt.CompareHashAndPassword(s.password.Hash, []byte(r.Password)) == nil}, nil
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
	cost, err := bcrypt.Cost(fixture.password.Hash)
	correct := fixture.password.UserId == u.ID && fixture.password.Username == u.Name && fixture.password.Email == u.Email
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
