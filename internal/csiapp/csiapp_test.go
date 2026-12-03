package csiapp_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/bear-san/csi-winsrv-iscsi/internal/csiapp"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/testutil/testpki"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func run(ctx context.Context, t *testing.T, args ...string) (int, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := csiapp.Main(ctx, args, &stdout, &stderr)

	return code, stdout.String() + stderr.String()
}

func TestMain_Usage(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		"no command":       nil,
		"unknown command":  {"frobnicate"},
		"unknown flag":     {"controller", "--nope"},
		"extra argument":   {"node", "extra"},
		"bad driver name":  {"controller", "--driver-name", "bad_name"},
		"bad log level":    {"controller", "--log-level", "loud"},
		"long driver name": {"node", "--driver-name", strings.Repeat("a", 64)},
	}

	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if code, out := run(t.Context(), t, args...); code != exitUsage {
				t.Errorf("Main(%v) = %d, want %d\n%s", args, code, exitUsage, out)
			}
		})
	}
}

func TestMain_Version(t *testing.T) {
	t.Parallel()

	code, out := run(t.Context(), t, "version")
	if code != exitOK || strings.TrimSpace(out) != csiapp.Version() {
		t.Errorf("Main(version) = %d, %q", code, out)
	}
}

func TestMain_Errors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	tests := map[string][]string{
		"missing config":         {"controller", "--config", filepath.Join(dir, "missing.yaml")},
		"missing initiator name": {"node", "--host-root", dir},
	}

	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if code, out := run(t.Context(), t, args...); code != exitError {
				t.Errorf("Main(%v) = %d, want %d\n%s", args, code, exitError, out)
			}
		})
	}
}

func writeControllerConfig(t *testing.T, dir string) string {
	t.Helper()

	files := testpki.NewCA(t).WriteFiles(t, dir, "controller.test")
	config := "backends:\n" +
		"  - name: winsrv01\n" +
		"    endpoint: 127.0.0.1:9443\n" +
		"    tls:\n" +
		"      caFile: " + files.CAFile + "\n" +
		"      certFile: " + files.CertFile + "\n" +
		"      keyFile: " + files.KeyFile + "\n"
	path := filepath.Join(dir, "controller.yaml")

	err := os.WriteFile(path, []byte(config), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestMain_Controller_BadMetricsAddress(t *testing.T) {
	t.Parallel()

	config := writeControllerConfig(t, t.TempDir())

	code, out := run(t.Context(), t, "controller", "--config", config, "--metrics-address", "256.0.0.1:x")
	if code != exitError {
		t.Errorf("Main() = %d, want %d\n%s", code, exitError, out)
	}
}

func TestMain_Controller_BadEndpoint(t *testing.T) {
	t.Parallel()

	config := writeControllerConfig(t, t.TempDir())

	code, out := run(t.Context(), t, "controller", "--config", config, "--endpoint", "tcp://127.0.0.1:1")
	if code != exitUsage {
		t.Errorf("Main() = %d, want %d\n%s", code, exitUsage, out)
	}
}

// serveCommand runs args until GetPluginInfo answers on the relative socket csi.sock, then stops it.
// Relative socket paths keep below the UNIX socket path limit regardless of the temporary directory.
func serveCommand(t *testing.T, args ...string) *csi.GetPluginInfoResponse {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)

	go func() {
		code, _ := run(ctx, t, append(args, "--endpoint", "unix://csi.sock")...)
		done <- code
	}()

	conn, err := grpc.NewClient("unix:csi.sock", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	// WaitForReady retries until the command has created the socket.
	info, err := csi.NewIdentityClient(conn).GetPluginInfo(ctx, &csi.GetPluginInfoRequest{}, grpc.WaitForReady(true))

	cancel()

	if code := <-done; code != exitOK {
		t.Errorf("Main(%v) = %d after cancellation, want %d", args, code, exitOK)
	}

	if err != nil {
		t.Fatalf("GetPluginInfo() error = %v", err)
	}

	return info
}

func TestMain_Controller(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	config := writeControllerConfig(t, dir)

	// A socket left over from a crashed process must not prevent the start.
	err := os.WriteFile(filepath.Join(dir, "csi.sock"), nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	info := serveCommand(t, "controller", "--config", config, "--driver-name", "test.csi.example.com",
		"--metrics-address", "127.0.0.1:0")
	if info.GetName() != "test.csi.example.com" {
		t.Errorf("GetPluginInfo() = %v", info)
	}
}

func TestMain_Node(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	iscsiDir := filepath.Join(dir, "host", "etc", "iscsi")

	err := os.MkdirAll(iscsiDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(
		filepath.Join(iscsiDir, "initiatorname.iscsi"),
		[]byte("InitiatorName=iqn.2004-10.com.ubuntu:01:n\n"),
		0o600,
	)
	if err != nil {
		t.Fatal(err)
	}

	info := serveCommand(
		t,
		"node",
		"--host-root",
		filepath.Join(dir, "host"),
		"--state-dir",
		filepath.Join(dir, "state"),
	)
	if info.GetName() != csiapp.DefaultDriverName {
		t.Errorf("GetPluginInfo() = %v", info)
	}
}

func TestServeListener(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- csiapp.ServeListener(ctx, lis, csiapp.ServeOptions{
			Logger:   slog.New(slog.DiscardHandler),
			Identity: driver.NewIdentity("test.csi.example.com", "v0", false),
		})
	}()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	_, err = csi.NewIdentityClient(conn).Probe(t.Context(), &csi.ProbeRequest{}, grpc.WaitForReady(true))
	if err != nil {
		t.Errorf("Probe() error = %v", err)
	}

	_, err = csi.NewNodeClient(conn).NodeGetInfo(t.Context(), &csi.NodeGetInfoRequest{})
	if err == nil {
		t.Error("NodeGetInfo() succeeded on a server without the node service")
	}

	cancel()

	if err = <-done; err != nil {
		t.Errorf("ServeListener() error = %v", err)
	}
}

func TestServeListener_Metrics(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	metricsLis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- csiapp.ServeListener(ctx, lis, csiapp.ServeOptions{
			Logger:          slog.New(slog.DiscardHandler),
			Identity:        driver.NewIdentity("test.csi.example.com", "v0", false),
			MetricsListener: metricsLis,
			Registry:        metrics.NewRegistry(),
		})
	}()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	_, err = csi.NewIdentityClient(conn).Probe(t.Context(), &csi.ProbeRequest{}, grpc.WaitForReady(true))
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}

	body := scrape(t, "http://"+metricsLis.Addr().String()+metrics.Path)
	if !strings.Contains(
		body,
		`csi_winsrv_iscsi_node_grpc_requests_total{code="OK",method="/csi.v1.Identity/Probe"} 1`,
	) {
		t.Errorf("metrics do not count the Probe call:\n%s", body)
	}

	cancel()

	if err = <-done; err != nil {
		t.Errorf("ServeListener() error = %v", err)
	}
}

func scrape(t *testing.T, url string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s error = %v", url, err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}
