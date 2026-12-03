package app

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/config"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
)

func TestResolvePortals(t *testing.T) {
	t.Parallel()

	configured := []string{"192.0.2.10:3260"}

	got, err := resolvePortals(t.Context(), configured, fake.New())
	if err != nil || !cmp.Equal(configured, got) {
		t.Errorf("resolvePortals(configured) = %v, %v", got, err)
	}

	client := fake.New(
		targetserver.Portal{Address: "0.0.0.0", Port: 3260},
		targetserver.Portal{Address: "127.0.0.1", Port: 3260},
		targetserver.Portal{Address: "fe80::1", Port: 3260},
		targetserver.Portal{Address: "not-an-ip", Port: 3260},
		targetserver.Portal{Address: "192.0.2.10", Port: 3260},
		targetserver.Portal{Address: "2001:db8::10", Port: 3260},
	)

	got, err = resolvePortals(t.Context(), nil, client)
	if err != nil {
		t.Fatalf("resolvePortals() error = %v", err)
	}

	want := []string{"192.0.2.10:3260", "[2001:db8::10]:3260"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("resolvePortals() mismatch (-want +got):\n%s", diff)
	}

	_, err = resolvePortals(t.Context(), nil, fake.New(targetserver.Portal{Address: "127.0.0.1", Port: 3260}))
	if err == nil {
		t.Error("resolvePortals() with only loopback portals succeeded")
	}
}

func TestPreparePools(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "pool")

	got, err := preparePools([]config.Pool{{Name: "default", Path: dir}}, true)
	if err != nil {
		t.Fatalf("preparePools() error = %v", err)
	}

	if diff := cmp.Diff([]volume.Pool{{Name: "default", Path: dir}}, got); diff != "" {
		t.Errorf("preparePools() mismatch (-want +got):\n%s", diff)
	}

	if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
		t.Errorf("pool directory was not created: %v", statErr)
	}

	blocker := filepath.Join(t.TempDir(), "file")

	err = os.WriteFile(blocker, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = preparePools([]config.Pool{{Name: "x", Path: filepath.Join(blocker, "pool")}}, true); err == nil {
		t.Error("preparePools() under a regular file succeeded")
	}

	if _, err = preparePools([]config.Pool{{Name: "x", Path: filepath.Join(blocker, "pool")}}, false); err != nil {
		t.Errorf("preparePools() without creation error = %v", err)
	}
}

func TestNewLogger(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer

	logger, closeFn, err := newLogger(config.Log{Level: "warn"}, &stderr)
	if err != nil {
		t.Fatalf("newLogger() error = %v", err)
	}

	logger.InfoContext(t.Context(), "hidden")
	logger.WarnContext(t.Context(), "shown")

	if err = closeFn(); err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(stderr.Bytes(), []byte("hidden")) || !bytes.Contains(stderr.Bytes(), []byte("shown")) {
		t.Errorf("stderr = %s", stderr.String())
	}

	path := filepath.Join(t.TempDir(), "agent.log")

	logger, closeFn, err = newLogger(config.Log{Level: "info", File: path}, &stderr)
	if err != nil {
		t.Fatalf("newLogger(file) error = %v", err)
	}

	logger.InfoContext(t.Context(), "to file")

	if err = closeFn(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("to file")) {
		t.Errorf("log file = %s, %v", data, err)
	}

	if _, _, err = newLogger(config.Log{Level: "loud"}, &stderr); err == nil {
		t.Error("newLogger() with a bad level succeeded")
	}

	if _, _, err = newLogger(config.Log{Level: "info", File: t.TempDir()}, &stderr); err == nil {
		t.Error("newLogger() with a directory as the file succeeded")
	}
}

func TestNewClient(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	c, err := newClient(&config.Config{Backend: config.BackendFake}, logger)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := c.(*fake.Client); !ok {
		t.Errorf("newClient(fake) = %T", c)
	}

	c, err = newClient(&config.Config{Backend: config.BackendPowerShell}, logger)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := c.(*powershell.Client); !ok {
		t.Errorf("newClient(powershell) = %T", c)
	}
}
