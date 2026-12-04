package csiapp_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/csiapp"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mtls"
	"github.com/bear-san/csi-winsrv-iscsi/internal/testutil/testpki"
)

type listingAgent struct {
	agentv1.UnimplementedAgentServiceServer
}

func (listingAgent) ListVolumes(context.Context, *agentv1.ListVolumesRequest) (*agentv1.ListVolumesResponse, error) {
	return &agentv1.ListVolumesResponse{Volumes: []*agentv1.Volume{
		{Pool: "default", Name: "pvc-a", CsiName: "pvc-a"},
		{Pool: "default", Name: "pvc-b", CsiName: "pvc-b"},
	}}, nil
}

// startListingAgent serves listingAgent over mTLS and returns a controller configuration that reaches it.
func startListingAgent(t *testing.T) string {
	t.Helper()

	ca := testpki.NewCA(t)
	dir := t.TempDir()
	serverFiles := ca.WriteFiles(t, t.TempDir(), "agent.test")
	clientFiles := ca.WriteFiles(t, t.TempDir(), "controller.test")

	tlsCfg, err := mtls.NewServerConfig(mtls.ServerFiles{
		CertFile:     serverFiles.CertFile,
		KeyFile:      serverFiles.KeyFile,
		ClientCAFile: serverFiles.CAFile,
	}, []string{"controller.test"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)))
	agentv1.RegisterAgentServiceServer(srv, listingAgent{})

	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	config := "backends:\n" +
		"  - name: winsrv01\n" +
		"    endpoint: " + lis.Addr().String() + "\n" +
		"    serverName: agent.test\n" +
		"    tls:\n" +
		"      caFile: " + clientFiles.CAFile + "\n" +
		"      certFile: " + clientFiles.CertFile + "\n" +
		"      keyFile: " + clientFiles.KeyFile + "\n"
	path := filepath.Join(dir, "controller.yaml")

	err = os.WriteFile(path, []byte(config), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func writePVList(t *testing.T, data string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "pvs.json")

	err := os.WriteFile(path, []byte(data), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestMain_Orphans(t *testing.T) {
	t.Parallel()

	config := startListingAgent(t)
	pvs := writePVList(t, `{"kind": "List", "items": [{"metadata": {"name": "pv-a"},
		"spec": {"csi": {"driver": "`+csiapp.DefaultDriverName+`", "volumeHandle": "winsrv01/default/pvc-a"}}}]}`)

	var stdout, stderr bytes.Buffer

	code := csiapp.Main(t.Context(), []string{"orphans", "--config", config, "--pv-list", pvs}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("Main(orphans) = %d\n%s", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), "winsrv01/default/pvc-b") ||
		strings.Contains(stdout.String(), "winsrv01/default/pvc-a") {
		t.Errorf("report does not list exactly pvc-b as an orphan:\n%s", stdout.String())
	}
}

func TestMain_OrphansErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	config := writeControllerConfig(t, dir)
	empty := writePVList(t, `{"kind": "List", "items": []}`)

	tests := map[string]struct {
		args []string
		want int
	}{
		"missing PV list": {[]string{"--config", config, "--pv-list", filepath.Join(dir, "none.json")}, exitError},
		"bad PV list":     {[]string{"--config", config, "--pv-list", writePVList(t, "{")}, exitError},
		"missing config":  {[]string{"--config", filepath.Join(dir, "none.yaml"), "--pv-list", empty}, exitError},
		"agent down":      {[]string{"--config", config, "--pv-list", empty, "--timeout", "100ms"}, exitError},
		"bad flag":        {[]string{"--nope"}, exitUsage},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			code, out := run(t.Context(), t, append([]string{"orphans"}, tt.args...)...)
			if code != tt.want {
				t.Errorf("Main() = %d, want %d\n%s", code, tt.want, out)
			}
		})
	}
}
