package app_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/agentmetrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/app"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/config"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/testutil/testpki"
)

const (
	serverName = "agent.test"
	clientName = "controller.test"
	portal     = "192.0.2.10:3260"
)

type agentEnv struct {
	ca     *testpki.CA
	files  testpki.Files
	config *config.Config
}

func newEnv(t *testing.T) agentEnv {
	t.Helper()

	ca := testpki.NewCA(t)
	files := ca.WriteFiles(t, t.TempDir(), serverName)

	return agentEnv{
		ca:    ca,
		files: files,
		config: &config.Config{
			Backend: config.BackendFake,
			TLS: config.TLS{
				CertFile:           files.CertFile,
				KeyFile:            files.KeyFile,
				ClientCAFile:       files.CAFile,
				AllowedClientNames: []string{clientName},
			},
			ISCSI: config.ISCSI{Portals: []string{portal}},
			Pools: []config.Pool{{Name: "default", Path: `D:\csi`}},
			Limits: config.Limits{
				MaxVolumeSizeBytes:      1 << 40,
				MaxConcurrentOperations: 2,
				OperationTimeout:        time.Minute,
			},
		},
	}
}

func (e agentEnv) dial(t *testing.T, addr, name string) agentv1.AgentServiceClient {
	t.Helper()

	cert := e.ca.Issue(t, name)

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      e.ca.Pool(),
		ServerName:   serverName,
		Certificates: []tls.Certificate{cert},
	})))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return agentv1.NewAgentServiceClient(conn)
}

func listen(t *testing.T) net.Listener {
	t.Helper()

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return lis
}

func TestServeListener(t *testing.T) {
	t.Parallel()

	env := newEnv(t)
	lis := listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- app.ServeListener(ctx, app.Options{
			Config:   env.config,
			Logger:   slog.New(slog.DiscardHandler),
			Client:   fake.New(),
			Listener: lis,
		})
	}()

	c := env.dial(t, lis.Addr().String(), clientName)

	info, err := c.GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}

	if len(info.GetPortals()) != 1 || info.GetPortals()[0] != portal {
		t.Errorf("GetInfo().Portals = %v", info.GetPortals())
	}

	_, err = c.CreateVolume(t.Context(), &agentv1.CreateVolumeRequest{Name: "pvc-1", CsiName: "pvc-1"})
	if err != nil {
		t.Errorf("CreateVolume() error = %v", err)
	}

	intruder := env.dial(t, lis.Addr().String(), "intruder.test")

	_, err = intruder.GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("GetInfo() from a disallowed client error = %v, want Unavailable", err)
	}

	cancel()

	if err = <-done; err != nil {
		t.Errorf("ServeListener() error = %v", err)
	}
}

func TestServeListener_StartupFailures(t *testing.T) {
	t.Parallel()

	errBackend := errors.New("backend down")

	tests := []struct {
		name   string
		mutate func(*config.Config, *fake.Client)
	}{
		{
			name:   "prerequisites",
			mutate: func(_ *config.Config, c *fake.Client) { c.SetError(fake.OpCheckPrerequisites, errBackend) },
		},
		{
			name: "portal detection",
			mutate: func(cfg *config.Config, c *fake.Client) {
				cfg.ISCSI.Portals = nil
				c.SetError(fake.OpGetPortals, errBackend)
			},
		},
		{name: "invalid pool", mutate: func(cfg *config.Config, _ *fake.Client) { cfg.Pools[0].Path = "relative" }},
		{
			name:   "missing certificate",
			mutate: func(cfg *config.Config, _ *fake.Client) { cfg.TLS.CertFile += ".missing" },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := newEnv(t)
			client := fake.New()
			tt.mutate(env.config, client)

			err := app.ServeListener(t.Context(), app.Options{
				Config:   env.config,
				Logger:   slog.New(slog.DiscardHandler),
				Client:   client,
				Listener: listen(t),
			})
			if err == nil {
				t.Error("ServeListener() error = nil, want a startup failure")
			}
		})
	}
}

func TestServeListener_DetectsPortals(t *testing.T) {
	t.Parallel()

	env := newEnv(t)
	env.config.ISCSI.Portals = nil
	lis := listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- app.ServeListener(ctx, app.Options{
			Config:   env.config,
			Logger:   slog.New(slog.DiscardHandler),
			Client:   fake.New(targetserver.Portal{Address: "192.0.2.20", Port: 3260}),
			Listener: lis,
		})
	}()

	info, err := env.dial(t, lis.Addr().String(), clientName).GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}

	if got := info.GetPortals(); len(got) != 1 || got[0] != "192.0.2.20:3260" {
		t.Errorf("GetInfo().Portals = %v, want the detected portal", got)
	}

	cancel()

	if err = <-done; err != nil {
		t.Errorf("ServeListener() error = %v", err)
	}
}

func TestMain_Version(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	if code := app.Main(t.Context(), []string{"version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("Main(version) = %d, stderr = %s", code, stderr.String())
	}

	if strings.TrimSpace(stdout.String()) != app.Version() || app.Version() == "" {
		t.Errorf("version output = %q", stdout.String())
	}
}

func TestMain_Usage(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"bogus"}, {"run", "--bogus"}, {"run", "extra"}, {"uninstall", "--x"}} {
		var stdout, stderr bytes.Buffer

		if code := app.Main(t.Context(), args, &stdout, &stderr); code != 2 {
			t.Errorf("Main(%v) = %d, want 2", args, code)
		}

		if !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("Main(%v) stderr = %q, want usage", args, stderr.String())
		}
	}
}

func writeConfig(t *testing.T, env agentEnv, extra string) string {
	t.Helper()

	dir := t.TempDir()
	data := "listen: 127.0.0.1:0\nbackend: fake\n" +
		"tls:\n" +
		"  certFile: '" + env.files.CertFile + "'\n" +
		"  keyFile: '" + env.files.KeyFile + "'\n" +
		"  clientCAFile: '" + env.files.CAFile + "'\n" +
		"  allowedClientNames: [" + clientName + "]\n" +
		"iscsi:\n  portals: ['" + portal + "']\n" +
		"pools:\n  - {name: default, path: 'D:\\csi'}\n" +
		"log:\n  file: '" + filepath.Join(dir, "agent.log") + "'\n" + extra
	path := filepath.Join(dir, "agent.yaml")

	err := os.WriteFile(path, []byte(data), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestMain_Run(t *testing.T) {
	t.Parallel()

	// Extra lines continue the log section, so metrics starts a new top-level key.
	path := writeConfig(t, newEnv(t), "metrics:\n  listen: 127.0.0.1:0\n")

	// The agent runs until the context ends, which stands in for a stop signal.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	var stdout, stderr bytes.Buffer

	if code := app.Main(ctx, []string{"run", "--config", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("Main(run) = %d, stderr = %s", code, stderr.String())
	}

	logData, err := os.ReadFile(filepath.Join(filepath.Dir(path), "agent.log"))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(logData, []byte("agent started")) || !bytes.Contains(logData, []byte("agent stopped")) {
		t.Errorf("log = %s", logData)
	}
}

func TestMain_RunErrors(t *testing.T) {
	t.Parallel()

	env := newEnv(t)

	tests := map[string][]string{
		"missing config": {"run", "--config", filepath.Join(t.TempDir(), "missing.yaml")},
		"bad log level":  {"run", "--config", writeConfig(t, env, "  level: loud\n")},
		"bad metrics":    {"run", "--config", writeConfig(t, env, "metrics:\n  listen: 256.0.0.1:1\n")},
	}

	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			if code := app.Main(t.Context(), args, &stdout, &stderr); code != 1 {
				t.Errorf("Main() = %d, want 1 (stderr = %s)", code, stderr.String())
			}
		})
	}
}

func TestMain_ServiceCommandsUnsupported(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("installing a real service is out of scope for unit tests")
	}

	path := writeConfig(t, newEnv(t), "")

	for _, args := range [][]string{{"install", "--config", path}, {"uninstall"}} {
		var stdout, stderr bytes.Buffer

		if code := app.Main(t.Context(), args, &stdout, &stderr); code != 1 {
			t.Errorf("Main(%v) = %d, want 1", args, code)
		}
	}

	var stdout, stderr bytes.Buffer

	missing := []string{"install", "--config", filepath.Join(t.TempDir(), "missing.yaml")}
	if code := app.Main(t.Context(), missing, &stdout, &stderr); code != 1 {
		t.Errorf("Main(install with missing config) = %d, want 1", code)
	}
}

func TestServeListener_Metrics(t *testing.T) {
	t.Parallel()

	env := newEnv(t)
	env.config.Metrics.RefreshInterval = time.Hour
	lis, metricsLis := listen(t), listen(t)
	reg := metrics.NewRegistry()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- app.ServeListener(ctx, app.Options{
			Config:          env.config,
			Logger:          slog.New(slog.DiscardHandler),
			Client:          fake.New(),
			Listener:        lis,
			Registry:        reg,
			Metrics:         agentmetrics.New(reg),
			MetricsListener: metricsLis,
		})
	}()

	c := env.dial(t, lis.Addr().String(), clientName)

	if _, err := c.GetInfo(t.Context(), &agentv1.GetInfoRequest{}); err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}

	body := scrape(t, "http://"+metricsLis.Addr().String()+metrics.Path)

	// The inventory gauges are not checked here because the first refresh races with the scrape.
	want := `csi_winsrv_iscsi_agent_grpc_requests_total{code="OK",method="/csiwinsrviscsi.agent.v1.AgentService/GetInfo"} 1`
	if !strings.Contains(body, want) {
		t.Errorf("metrics lack %s:\n%s", want, body)
	}

	cancel()

	if err := <-done; err != nil {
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
