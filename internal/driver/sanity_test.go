package driver_test

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/kubernetes-csi/csi-test/v5/pkg/sanity"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/server"
	targetfake "github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
	initiatorfake "github.com/bear-san/csi-winsrv-iscsi/internal/iscsi/fake"
	mounterfake "github.com/bear-san/csi-winsrv-iscsi/internal/mounter/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const (
	sanityBackend = "winsrv01"
	sanityNodeID  = "iqn.2004-10.com.example:sanity-node"
	sanityPortal  = "192.0.2.10:3260"
	bufSize       = 1 << 20
)

// startAgent serves the real agent stack over an in-memory connection, backed by the fake target server,
// so that the sanity test also covers the controller's use of the agent API.
func startAgent(t *testing.T) agentv1.AgentServiceClient {
	t.Helper()

	manager, err := volume.NewManager(targetfake.New(), volume.Config{
		Pools:            []volume.Pool{{Name: "default", Path: `D:\csi`}},
		Portals:          []string{sanityPortal},
		MaxCapacityBytes: 1 << 40,
	})
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.DiscardHandler)
	agent := server.New(manager, logger, server.Config{Version: "sanity"})
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	agentv1.RegisterAgentServiceServer(srv, agent)

	go func() { _ = srv.Serve(lis) }()

	conn, err := grpc.NewClient("passthrough:///agent",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = conn.Close()

		srv.Stop()

		_ = agent.Drain(context.Background())
	})

	return agentv1.NewAgentServiceClient(conn)
}

func startDriver(t *testing.T, agent agentv1.AgentServiceClient, devDir string) string {
	t.Helper()

	devicePath := fakeDevicePath(devDir)

	initiator := initiatorfake.New(func(s initiatorfake.Session) {
		// Stands in for udev, which creates the by-path link once the LUN shows up.
		err := os.WriteFile(devicePath(s.Portal, s.Target, 0), nil, 0o600)
		if err != nil {
			t.Errorf("create device: %v", err)
		}
	})

	agents := agentclient.NewSet(map[string]agentclient.Agent{sanityBackend: {Client: agent}})
	node := driver.NewNode(
		driver.NodeConfig{NodeID: sanityNodeID, DevicePath: devicePath},
		initiator,
		mounterfake.New(),
		stage.NewStore(filepath.Join(t.TempDir(), "stage")),
	)

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(driver.UnaryInterceptor(slog.New(slog.DiscardHandler))))
	csi.RegisterIdentityServer(srv, driver.NewIdentity("winsrv-iscsi.csi.in-forest.cloud", "sanity", true))
	csi.RegisterControllerServer(srv, driver.NewController(agents))
	csi.RegisterNodeServer(srv, node)

	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(srv.Stop)

	return lis.Addr().String()
}

func writeSanitySecrets(t *testing.T, dir string) string {
	t.Helper()

	creds := "  " + chap.KeyUsername + ": node\n" +
		"  " + chap.KeyPassword + ": secret-aaaaaa\n" +
		"  " + chap.KeyUsernameIn + ": target\n" +
		"  " + chap.KeyPasswordIn + ": secret-bbbbbb\n"
	path := filepath.Join(dir, "secrets.yaml")

	err := os.WriteFile(path, []byte("ControllerPublishVolumeSecret:\n"+creds+"NodeStageVolumeSecret:\n"+creds), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

//nolint:paralleltest // Ginkgo runs one suite per process and must not share it with parallel tests.
func TestSanity(t *testing.T) {
	addr := startDriver(t, startAgent(t), t.TempDir())
	dir := t.TempDir()

	cfg := sanity.NewTestConfig()
	cfg.Address = addr
	cfg.TargetPath = filepath.Join(dir, "target")
	cfg.StagingPath = filepath.Join(dir, "staging")
	cfg.TestVolumeParameters = map[string]string{driver.ParamBackend: sanityBackend}
	cfg.IdempotentCount = 3
	// Mutual CHAP covers the most code; plain logins are covered by the unit tests.
	cfg.SecretsFile = writeSanitySecrets(t, dir)

	sanity.Test(t, cfg)
}
