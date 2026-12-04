package agentclient_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"

	"github.com/google/go-cmp/cmp"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mtls"
	"github.com/bear-san/csi-winsrv-iscsi/internal/requestid"
	"github.com/bear-san/csi-winsrv-iscsi/internal/testutil/testpki"
)

const (
	agentName      = "agent.test"
	controllerName = "controller.test"
)

type recordingAgent struct {
	agentv1.UnimplementedAgentServiceServer

	requestIDs chan []string
}

func (a *recordingAgent) GetInfo(ctx context.Context, _ *agentv1.GetInfoRequest) (*agentv1.GetInfoResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	a.requestIDs <- md.Get(agentclient.RequestIDKey)

	return &agentv1.GetInfoResponse{Version: "test"}, nil
}

// startAgent serves a recording agent over mTLS and returns its address and the client TLS files.
func startAgent(t *testing.T) (string, *recordingAgent, testpki.Files) {
	t.Helper()

	ca := testpki.NewCA(t)
	serverFiles := ca.WriteFiles(t, t.TempDir(), agentName)

	tlsCfg, err := mtls.NewServerConfig(mtls.ServerFiles{
		CertFile:     serverFiles.CertFile,
		KeyFile:      serverFiles.KeyFile,
		ClientCAFile: serverFiles.CAFile,
	}, []string{controllerName}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	agent := &recordingAgent{requestIDs: make(chan []string, 1)}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)))
	agentv1.RegisterAgentServiceServer(srv, agent)

	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	return lis.Addr().String(), agent, ca.WriteFiles(t, t.TempDir(), controllerName)
}

func TestDial(t *testing.T) {
	t.Parallel()

	addr, agent, files := startAgent(t)
	cfg := &agentclient.Config{Backends: []agentclient.Backend{{
		Name:       "winsrv01",
		Endpoint:   addr,
		ServerName: agentName,
		TLS:        agentclient.TLS{CAFile: files.CAFile, CertFile: files.CertFile, KeyFile: files.KeyFile},
		Portals:    []string{"192.0.2.10:3260"},
	}}}

	set, err := agentclient.Dial(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}

	t.Cleanup(func() { _ = set.Close() })

	a, err := set.Resolve("winsrv01")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	if len(a.Portals) != 1 {
		t.Errorf("Portals = %v, want the configured override", a.Portals)
	}

	ctx := requestid.With(t.Context(), "req-1")

	_, err = a.Client.GetInfo(ctx, &agentv1.GetInfoRequest{})
	if err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}

	if ids := <-agent.requestIDs; len(ids) != 1 || ids[0] != "req-1" {
		t.Errorf("agent saw request IDs %v, want [req-1]", ids)
	}

	if _, err = set.Resolve("winsrv02"); !errors.Is(err, agentclient.ErrUnknownBackend) {
		t.Errorf("Resolve(unknown) error = %v, want ErrUnknownBackend", err)
	}
}

func TestDial_WithoutRequestID(t *testing.T) {
	t.Parallel()

	addr, agent, files := startAgent(t)
	cfg := &agentclient.Config{Backends: []agentclient.Backend{{
		Name: "winsrv01", Endpoint: addr, ServerName: agentName,
		TLS: agentclient.TLS{CAFile: files.CAFile, CertFile: files.CertFile, KeyFile: files.KeyFile},
	}}}

	set, err := agentclient.Dial(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = set.Close() })

	a, err := set.Resolve("winsrv01")
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Client.GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if ids := <-agent.requestIDs; len(ids) != 0 {
		t.Errorf("agent saw request IDs %v, want none", ids)
	}
}

func TestDial_InvalidTLS(t *testing.T) {
	t.Parallel()

	cfg := &agentclient.Config{Backends: []agentclient.Backend{{
		Name: "winsrv01", Endpoint: "127.0.0.1:9443",
		TLS: agentclient.TLS{CAFile: "missing", CertFile: "missing", KeyFile: "missing"},
	}}}

	if _, err := agentclient.Dial(cfg, slog.New(slog.DiscardHandler)); err == nil {
		t.Error("Dial() with missing TLS files succeeded")
	}
}

func TestNewSet(t *testing.T) {
	t.Parallel()

	set := agentclient.NewSet(map[string]agentclient.Agent{"winsrv02": {}, "winsrv01": {}})

	if _, err := set.Resolve("winsrv01"); err != nil {
		t.Errorf("Resolve() error = %v", err)
	}

	if diff := cmp.Diff([]string{"winsrv01", "winsrv02"}, set.Backends()); diff != "" {
		t.Errorf("Backends() mismatch (-want +got):\n%s", diff)
	}

	if err := set.Close(); err != nil {
		t.Errorf("Close() error = %v", err)
	}
}
