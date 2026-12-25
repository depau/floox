package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/depau/floox/internal/config"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// dexBinary is where the all-in-one image keeps dex.
var dexBinary = "/usr/local/bin/dex"

var errDexExited = errors.New("dex exited")

// startDex runs dex until ctx ends. The returned context also ends when dex
// exits by itself; stop ends dex, waits for it, and then says so.
func startDex(ctx context.Context, cfg config.Config) (_ context.Context, stop func() error, err error) {
	type object = map[string]any
	raw, err := json.Marshal(object{ // dex reads YAML, so JSON too
		"issuer":           cfg.OIDCIssuer,
		"storage":          object{"type": "sqlite3", "config": object{"file": filepath.Join(cfg.DataDir, "dex.db")}},
		"web":              object{"http": strings.TrimPrefix(cfg.DexProxyURL, "http://")},
		"grpc":             object{"addr": cfg.DexGRPCAddr},
		"frontend":         object{"dir": "/srv/dex/web", "theme": "floox", "issuer": "Floox"},
		"enablePasswordDB": true,
		"oauth2":           object{"skipApprovalScreen": true},
		"staticClients": []object{{
			"id": cfg.OIDCClientID, "name": "Floox", "secret": cfg.OIDCClientSecret,
			"redirectURIs": []string{cfg.PublicURL + "/auth/callback"},
		}},
	})
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(cfg.DataDir, "dex.json")
	os.Remove(path) // WriteFile keeps an existing file's mode
	if err = os.WriteFile(path, raw, 0o600); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	cmd := exec.CommandContext(ctx, dexBinary, "serve", path)
	cmd.Env = []string{} // Floox's holds secrets
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Start(); err != nil {
		cancel(nil)
		return nil, nil, err
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		cancel(fmt.Errorf("%w: %s", errDexExited, cmd.ProcessState))
		close(exited)
	}()
	return ctx, func() error {
		cancel(nil)
		<-exited
		if cause := context.Cause(ctx); errors.Is(cause, errDexExited) {
			return cause
		}
		return nil
	}, nil
}
