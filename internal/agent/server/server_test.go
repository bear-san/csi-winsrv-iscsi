package server_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/testing/protocmp"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/server"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	volName = "pvc-1"
	iqnA    = "iqn.2004-10.com.ubuntu:01:aaaa"
	iqnB    = "iqn.2004-10.com.ubuntu:01:bbbb"
	portal  = "192.0.2.10:3260"
	gib     = 1 << 30
)

var errInjected = errors.New("injected")

type gate struct {
	entered chan struct{}
	release chan struct{}
}

// blockCreate makes NewVirtualDisk wait until the gate is released, so tests can observe an in-flight operation.
func blockCreate(client *fake.Client) *gate {
	g := &gate{entered: make(chan struct{}, 1), release: make(chan struct{})}
	client.SetHook(func(ctx context.Context, called fake.Op) error {
		if called != fake.OpNewVirtualDisk {
			return nil
		}

		select {
		case g.entered <- struct{}{}:
		default:
		}

		select {
		case <-g.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	return g
}

func startServer(
	t *testing.T,
	client *fake.Client,
	cfg server.Config,
) (agentv1.AgentServiceClient, *server.Server) {
	t.Helper()

	m, err := volume.NewManager(client, volume.Config{
		Pools:            []volume.Pool{{Name: "default", Path: `D:\csi`}},
		Portals:          []string{portal},
		MaxCapacityBytes: 1 << 40,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	logger := slog.New(slog.DiscardHandler)
	srv := server.New(m, logger, cfg)
	g := grpc.NewServer(grpc.UnaryInterceptor(server.UnaryInterceptor(logger)))
	agentv1.RegisterAgentServiceServer(g, srv)

	lis := bufconn.Listen(1 << 20)
	served := make(chan error, 1)

	go func() { served <- g.Serve(lis) }()

	t.Cleanup(func() {
		g.Stop()
		<-served
	})

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return agentv1.NewAgentServiceClient(conn), srv
}

func createReq() *agentv1.CreateVolumeRequest {
	return &agentv1.CreateVolumeRequest{Name: volName, CsiName: volName, CapacityBytes: gib}
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()

	if got := status.Code(err); got != want {
		t.Errorf("code = %s, want %s (error = %v)", got, want, err)
	}
}

func TestServer_GetInfo(t *testing.T) {
	t.Parallel()

	c, _ := startServer(t, fake.New(), server.Config{Version: "v0.1.0"})

	got, err := c.GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}

	want := &agentv1.GetInfoResponse{
		Version: "v0.1.0",
		Pools:   []*agentv1.Pool{{Name: "default"}},
		Portals: []string{portal},
	}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("GetInfo() mismatch (-want +got):\n%s", diff)
	}
}

func TestServer_VolumeLifecycle(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{})

	created, err := c.CreateVolume(t.Context(), createReq())
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}

	want := &agentv1.Volume{
		Pool:          "default",
		Name:          volName,
		CsiName:       volName,
		CapacityBytes: gib,
		VhdType:       agentv1.VhdType_VHD_TYPE_DYNAMIC,
		TargetIqn:     "iqn.1991-05.com.microsoft:fake-pvc-1-target",
		Portals:       []string{portal},
	}
	if diff := cmp.Diff(want, created.GetVolume(), protocmp.Transform()); diff != "" {
		t.Errorf("CreateVolume() mismatch (-want +got):\n%s", diff)
	}

	allowed, err := c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
		Pool: "default", Name: volName, InitiatorIqn: iqnA, Exclusive: true,
	})
	if err != nil {
		t.Fatalf("AllowInitiator() error = %v", err)
	}

	if diff := cmp.Diff([]string{iqnA}, allowed.GetVolume().GetInitiatorIqns()); diff != "" {
		t.Errorf("InitiatorIqns mismatch (-want +got):\n%s", diff)
	}

	_, err = c.DenyInitiator(t.Context(), &agentv1.DenyInitiatorRequest{
		Pool: "default", Name: volName, InitiatorIqn: iqnA,
	})
	if err != nil {
		t.Fatalf("DenyInitiator() error = %v", err)
	}

	got, err := c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Pool: "default", Name: volName})
	if err != nil {
		t.Fatalf("GetVolume() error = %v", err)
	}

	if diff := cmp.Diff(want, got.GetVolume(), protocmp.Transform()); diff != "" {
		t.Errorf("GetVolume() mismatch (-want +got):\n%s", diff)
	}

	_, err = c.DeleteVolume(t.Context(), &agentv1.DeleteVolumeRequest{Pool: "default", Name: volName})
	if err != nil {
		t.Fatalf("DeleteVolume() error = %v", err)
	}

	_, err = c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Pool: "default", Name: volName})
	wantCode(t, err, codes.NotFound)
}

func TestServer_AllowInitiator_Chap(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{})

	if _, err := c.CreateVolume(t.Context(), createReq()); err != nil {
		t.Fatal(err)
	}

	initiator := &agentv1.ChapCredentials{Username: "node", Secret: "secret-aaaaaa"}
	target := &agentv1.ChapCredentials{Username: "target", Secret: "secret-bbbbbb"}

	resp, err := c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
		Name: volName, InitiatorIqn: iqnA, Exclusive: true, Chap: initiator, ReverseChap: target,
	})
	if err != nil {
		t.Fatalf("AllowInitiator() error = %v", err)
	}

	if !resp.GetVolume().GetChapEnabled() || !resp.GetVolume().GetReverseChapEnabled() {
		t.Errorf("AllowInitiator() volume = %v, want CHAP and reverse CHAP enabled", resp.GetVolume())
	}

	want := chap.Auth{
		Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"},
		Target:    chap.Credential{Username: "target", Secret: "secret-bbbbbb"},
	}
	if diff := cmp.Diff(want, client.Chap(volName)); diff != "" {
		t.Errorf("target CHAP mismatch (-want +got):\n%s", diff)
	}

	_, err = c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
		Name: volName, InitiatorIqn: iqnA, ReverseChap: target,
	})
	wantCode(t, err, codes.InvalidArgument)
}

func TestServer_CreateVolume_Fixed(t *testing.T) {
	t.Parallel()

	c, _ := startServer(t, fake.New(), server.Config{})
	req := createReq()
	req.VhdType = agentv1.VhdType_VHD_TYPE_FIXED

	got, err := c.CreateVolume(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}

	if got.GetVolume().GetVhdType() != agentv1.VhdType_VHD_TYPE_FIXED {
		t.Errorf("VhdType = %s, want FIXED", got.GetVolume().GetVhdType())
	}

	req.VhdType = agentv1.VhdType(99)
	_, err = c.CreateVolume(t.Context(), req)
	wantCode(t, err, codes.InvalidArgument)
}

func TestServer_ErrorCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(t *testing.T, c agentv1.AgentServiceClient, client *fake.Client)
		call  func(ctx context.Context, c agentv1.AgentServiceClient) error
		want  codes.Code
	}{
		{
			name: "invalid name",
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.CreateVolume(ctx, &agentv1.CreateVolumeRequest{Name: "Bad", CsiName: "x"})

				return err
			},
			want: codes.InvalidArgument,
		},
		{
			name: "too large",
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.CreateVolume(ctx, &agentv1.CreateVolumeRequest{
					Name: volName, CsiName: volName, CapacityBytes: 1<<40 + 1,
				})

				return err
			},
			want: codes.OutOfRange,
		},
		{
			name:  "incompatible existing volume",
			setup: createVolume,
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.CreateVolume(ctx, &agentv1.CreateVolumeRequest{Name: volName, CsiName: "other"})

				return err
			},
			want: codes.AlreadyExists,
		},
		{
			name: "missing volume",
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.AllowInitiator(ctx, &agentv1.AllowInitiatorRequest{Name: volName, InitiatorIqn: iqnA})

				return err
			},
			want: codes.NotFound,
		},
		{
			name: "published to another node",
			setup: func(t *testing.T, c agentv1.AgentServiceClient, client *fake.Client) {
				t.Helper()
				createVolume(t, c, client)

				_, err := c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
					Name: volName, InitiatorIqn: iqnA, Exclusive: true,
				})
				if err != nil {
					t.Fatal(err)
				}
			},
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.AllowInitiator(ctx, &agentv1.AllowInitiatorRequest{
					Name: volName, InitiatorIqn: iqnB, Exclusive: true,
				})

				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "in use",
			setup: func(t *testing.T, c agentv1.AgentServiceClient, client *fake.Client) {
				t.Helper()
				createVolume(t, c, client)
				client.SetConnected(volName, true)
			},
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.DeleteVolume(ctx, &agentv1.DeleteVolumeRequest{Name: volName})

				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "unmanaged target",
			setup: func(t *testing.T, _ agentv1.AgentServiceClient, client *fake.Client) {
				t.Helper()

				if _, err := client.NewTarget(t.Context(), volName, "manual"); err != nil {
					t.Fatal(err)
				}
			},
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.GetVolume(ctx, &agentv1.GetVolumeRequest{Name: volName})

				return err
			},
			want: codes.FailedPrecondition,
		},
		{
			name: "backend failure",
			setup: func(t *testing.T, _ agentv1.AgentServiceClient, client *fake.Client) {
				t.Helper()
				client.SetError(fake.OpNewTarget, errInjected)
			},
			call: func(ctx context.Context, c agentv1.AgentServiceClient) error {
				_, err := c.CreateVolume(ctx, createReq())

				return err
			},
			want: codes.Internal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := fake.New()
			c, _ := startServer(t, client, server.Config{})

			if tt.setup != nil {
				tt.setup(t, c, client)
			}

			wantCode(t, tt.call(t.Context(), c), tt.want)
		})
	}
}

func createVolume(t *testing.T, c agentv1.AgentServiceClient, _ *fake.Client) {
	t.Helper()

	if _, err := c.CreateVolume(t.Context(), createReq()); err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}
}

func TestServer_AbortsConcurrentOperationOnSameVolume(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{})
	g := blockCreate(client)

	errc := make(chan error, 1)

	go func() {
		_, err := c.CreateVolume(t.Context(), createReq())
		errc <- err
	}()

	<-g.entered

	_, err := c.CreateVolume(t.Context(), createReq())
	wantCode(t, err, codes.Aborted)

	_, err = c.DeleteVolume(t.Context(), &agentv1.DeleteVolumeRequest{Name: volName})
	wantCode(t, err, codes.Aborted)

	other := createReq()
	other.Name, other.CsiName = "pvc-2", "pvc-2"

	client.SetHook(nil)

	if _, err = c.CreateVolume(t.Context(), other); err != nil {
		t.Errorf("CreateVolume() of another volume error = %v", err)
	}

	close(g.release)

	if err = <-errc; err != nil {
		t.Errorf("first CreateVolume() error = %v", err)
	}
}

func TestServer_OperationContinuesAfterCallerGivesUp(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, srv := startServer(t, client, server.Config{})
	g := blockCreate(client)

	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)

	go func() {
		_, err := c.CreateVolume(ctx, createReq())
		errc <- err
	}()

	<-g.entered
	cancel()
	wantCode(t, <-errc, codes.Canceled)

	_, err := c.CreateVolume(t.Context(), createReq())
	wantCode(t, err, codes.Aborted)

	close(g.release)

	if err = srv.Drain(t.Context()); err != nil {
		t.Fatalf("Drain() error = %v", err)
	}

	if _, err = c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Name: volName}); err != nil {
		t.Errorf("GetVolume() after the detached operation error = %v", err)
	}
}

func TestServer_OperationTimeout(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{OperationTimeout: 10 * time.Millisecond})
	blockCreate(client)

	_, err := c.CreateVolume(t.Context(), createReq())
	wantCode(t, err, codes.DeadlineExceeded)
}

func TestServer_DrainCancelsOperations(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, srv := startServer(t, client, server.Config{})
	g := blockCreate(client)

	errc := make(chan error, 1)

	go func() {
		_, err := c.CreateVolume(t.Context(), createReq())
		errc <- err
	}()

	<-g.entered

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := srv.Drain(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Drain() error = %v, want context.Canceled", err)
	}

	wantCode(t, <-errc, codes.Canceled)
}
