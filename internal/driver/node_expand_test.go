package driver_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/testing/protocmp"

	initiatorfake "github.com/bear-san/csi-winsrv-iscsi/internal/iscsi/fake"
	mounterfake "github.com/bear-san/csi-winsrv-iscsi/internal/mounter/fake"
)

func (e *nodeEnv) publish(t *testing.T) {
	t.Helper()

	e.stage(t)

	_, err := e.node.NodePublishVolume(t.Context(), e.publishRequest(false))
	if err != nil {
		t.Fatalf("NodePublishVolume() error = %v", err)
	}
}

func (e *nodeEnv) expandRequest(required int64) *csi.NodeExpandVolumeRequest {
	return &csi.NodeExpandVolumeRequest{
		VolumeId:          volumeID,
		VolumePath:        e.target,
		StagingTargetPath: e.staging,
		CapacityRange:     &csi.CapacityRange{RequiredBytes: required},
		VolumeCapability:  writer(),
	}
}

func TestNode_NodeExpandVolume(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.publish(t)
	env.mounter.SetDeviceSize(env.device(portal1), 2*gib)

	resp, err := env.node.NodeExpandVolume(t.Context(), env.expandRequest(2*gib))
	if err != nil {
		t.Fatalf("NodeExpandVolume() error = %v", err)
	}

	if resp.GetCapacityBytes() != 2*gib {
		t.Errorf("CapacityBytes = %d, want %d", resp.GetCapacityBytes(), 2*gib)
	}

	want := []initiatorfake.Session{{Target: targetIQN, Portal: portal1}}
	if diff := cmp.Diff(want, env.initiator.Rescans()); diff != "" {
		t.Errorf("rescans mismatch (-want +got):\n%s", diff)
	}

	if got := env.mounter.Resized(env.device(portal1)); got != env.staging {
		t.Errorf("file system resized at %q, want the staging path %s", got, env.staging)
	}
}

func TestNode_NodeExpandVolume_WithoutCapability(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.publish(t)

	req := env.expandRequest(gib)
	req.VolumeCapability = nil
	req.StagingTargetPath = ""

	if _, err := env.node.NodeExpandVolume(t.Context(), req); err != nil {
		t.Fatalf("NodeExpandVolume() error = %v", err)
	}

	if got := env.mounter.Resized(env.device(portal1)); got != env.target {
		t.Errorf("file system resized at %q, want the volume path %s", got, env.target)
	}
}

func TestNode_NodeExpandVolume_Block(t *testing.T) {
	t.Parallel()

	for _, withCapability := range []bool{true, false} {
		env := newNode(t, true)
		env.stageBlock(t)

		if _, err := env.node.NodePublishVolume(t.Context(), env.publishBlockRequest()); err != nil {
			t.Fatal(err)
		}

		req := env.expandRequest(gib)
		req.VolumeCapability = nil

		if withCapability {
			req.VolumeCapability = blockCapability()
		}

		if _, err := env.node.NodeExpandVolume(t.Context(), req); err != nil {
			t.Fatalf("NodeExpandVolume() error = %v", err)
		}

		if len(env.initiator.Rescans()) != 1 {
			t.Errorf("rescans = %v, want one", env.initiator.Rescans())
		}

		if got := env.mounter.Resized(env.device(portal1)); got != "" {
			t.Errorf("a raw block volume had its file system resized at %s", got)
		}
	}
}

func TestNode_NodeExpandVolume_SizeNotReached(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		env := newNode(t, true)
		env.publish(t)
		env.mounter.SetDeviceSize(env.device(portal1), gib)

		_, err := env.node.NodeExpandVolume(t.Context(), env.expandRequest(2*gib))
		wantCode(t, err, codes.DeadlineExceeded)

		if got := env.mounter.Resized(env.device(portal1)); got != "" {
			t.Error("the file system was resized before the device grew")
		}
	})
}

func TestNode_NodeExpandVolume_Errors(t *testing.T) {
	t.Parallel()

	injected := errors.New("injected")

	tests := map[string]struct {
		mutate  func(*nodeEnv, *csi.NodeExpandVolumeRequest)
		prepare func(*testing.T, *nodeEnv)
		want    codes.Code
	}{
		"no volume ID": {
			mutate: func(_ *nodeEnv, r *csi.NodeExpandVolumeRequest) { r.VolumeId = "" },
			want:   codes.InvalidArgument,
		},
		"no volume path": {
			mutate: func(_ *nodeEnv, r *csi.NodeExpandVolumeRequest) { r.VolumePath = "" },
			want:   codes.InvalidArgument,
		},
		"bad capability": {
			mutate: func(_ *nodeEnv, r *csi.NodeExpandVolumeRequest) {
				r.VolumeCapability = mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER, "")
			},
			want: codes.InvalidArgument,
		},
		"negative size": {
			mutate: func(_ *nodeEnv, r *csi.NodeExpandVolumeRequest) { r.CapacityRange.RequiredBytes = -1 },
			want:   codes.InvalidArgument,
		},
		"not staged": {
			mutate: func(_ *nodeEnv, r *csi.NodeExpandVolumeRequest) { r.VolumeId = "winsrv01/default/pvc-9" },
			want:   codes.NotFound,
		},
		"missing volume path": {
			mutate: func(e *nodeEnv, r *csi.NodeExpandVolumeRequest) {
				r.VolumeCapability = nil
				r.VolumePath = filepath.Join(e.staging, "missing")
			},
			want: codes.NotFound,
		},
		"device gone": {
			prepare: func(t *testing.T, e *nodeEnv) {
				t.Helper()

				if err := os.Remove(e.devicePath(portal1, targetIQN, 0)); err != nil {
					t.Fatal(err)
				}
			},
			want: codes.FailedPrecondition,
		},
		"rescan fails": {
			prepare: func(_ *testing.T, e *nodeEnv) {
				e.initiator.SetError(initiatorfake.OpRescan, func(initiatorfake.Session) error { return injected })
			},
			want: codes.Internal,
		},
		"size fails": {
			prepare: func(_ *testing.T, e *nodeEnv) { e.mounter.SetError(mounterfake.OpDeviceSize, injected) },
			want:    codes.Internal,
		},
		"resize fails": {
			prepare: func(_ *testing.T, e *nodeEnv) { e.mounter.SetError(mounterfake.OpResizeFS, injected) },
			want:    codes.Internal,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			env.publish(t)

			if tt.prepare != nil {
				tt.prepare(t, env)
			}

			req := env.expandRequest(gib)
			if tt.mutate != nil {
				tt.mutate(env, req)
			}

			_, err := env.node.NodeExpandVolume(t.Context(), req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestNode_NodeGetVolumeStats(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.publish(t)

	resp, err := env.node.NodeGetVolumeStats(t.Context(), &csi.NodeGetVolumeStatsRequest{
		VolumeId: volumeID, VolumePath: env.target,
	})
	if err != nil {
		t.Fatalf("NodeGetVolumeStats() error = %v", err)
	}

	st := mounterfake.DefaultStats()
	want := &csi.NodeGetVolumeStatsResponse{Usage: []*csi.VolumeUsage{
		{Unit: csi.VolumeUsage_BYTES, Total: st.TotalBytes, Available: st.AvailableBytes, Used: st.UsedBytes},
		{Unit: csi.VolumeUsage_INODES, Total: st.TotalInodes, Available: st.FreeInodes, Used: st.UsedInodes},
	}}
	if diff := cmp.Diff(want, resp, protocmp.Transform()); diff != "" {
		t.Errorf("NodeGetVolumeStats() mismatch (-want +got):\n%s", diff)
	}
}

func TestNode_NodeGetVolumeStats_Block(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.stageBlock(t)

	if _, err := env.node.NodePublishVolume(t.Context(), env.publishBlockRequest()); err != nil {
		t.Fatal(err)
	}

	env.mounter.SetDeviceSize(env.device(portal1), 3*gib)

	resp, err := env.node.NodeGetVolumeStats(t.Context(), &csi.NodeGetVolumeStatsRequest{
		VolumeId: volumeID, VolumePath: env.target,
	})
	if err != nil {
		t.Fatalf("NodeGetVolumeStats() error = %v", err)
	}

	want := &csi.NodeGetVolumeStatsResponse{Usage: []*csi.VolumeUsage{{Unit: csi.VolumeUsage_BYTES, Total: 3 * gib}}}
	if diff := cmp.Diff(want, resp, protocmp.Transform()); diff != "" {
		t.Errorf("NodeGetVolumeStats() mismatch (-want +got):\n%s", diff)
	}
}

func TestNode_NodeGetVolumeStats_Errors(t *testing.T) {
	t.Parallel()

	injected := errors.New("injected")

	tests := map[string]struct {
		req    func(*nodeEnv) *csi.NodeGetVolumeStatsRequest
		inject func(*nodeEnv)
		want   codes.Code
	}{
		"no volume ID": {
			req: func(e *nodeEnv) *csi.NodeGetVolumeStatsRequest {
				return &csi.NodeGetVolumeStatsRequest{VolumePath: e.target}
			},
			want: codes.InvalidArgument,
		},
		"no volume path": {
			req: func(*nodeEnv) *csi.NodeGetVolumeStatsRequest {
				return &csi.NodeGetVolumeStatsRequest{VolumeId: volumeID}
			},
			want: codes.InvalidArgument,
		},
		"missing path": {
			req: func(e *nodeEnv) *csi.NodeGetVolumeStatsRequest {
				return &csi.NodeGetVolumeStatsRequest{
					VolumeId:   volumeID,
					VolumePath: filepath.Join(e.target, "missing"),
				}
			},
			want: codes.NotFound,
		},
		"statfs fails": {
			req: func(e *nodeEnv) *csi.NodeGetVolumeStatsRequest {
				return &csi.NodeGetVolumeStatsRequest{VolumeId: volumeID, VolumePath: e.target}
			},
			inject: func(e *nodeEnv) { e.mounter.SetError(mounterfake.OpFilesystemStats, injected) },
			want:   codes.Internal,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			env.publish(t)

			if tt.inject != nil {
				tt.inject(env)
			}

			_, err := env.node.NodeGetVolumeStats(t.Context(), tt.req(env))
			wantCode(t, err, tt.want)
		})
	}
}
