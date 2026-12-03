package driver_test

import (
	"errors"
	"os"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"

	mounterfake "github.com/bear-san/csi-winsrv-iscsi/internal/mounter/fake"
)

func blockCapability() *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}
}

func (e *nodeEnv) stageBlock(t *testing.T) {
	t.Helper()

	req := e.stageRequest()
	req.VolumeCapability = blockCapability()

	_, err := e.node.NodeStageVolume(t.Context(), req)
	if err != nil {
		t.Fatalf("NodeStageVolume() error = %v", err)
	}
}

func (e *nodeEnv) publishBlockRequest() *csi.NodePublishVolumeRequest {
	req := e.publishRequest(false)
	req.VolumeCapability = blockCapability()

	return req
}

func TestNode_Block_StageAndPublish(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)

	for range 2 {
		env.stageBlock(t)
	}

	if len(env.mounter.Mounts()) != 0 {
		t.Errorf("staging a block volume mounted %v", env.mounter.Mounts())
	}

	for range 2 {
		_, err := env.node.NodePublishVolume(t.Context(), env.publishBlockRequest())
		if err != nil {
			t.Fatalf("NodePublishVolume() error = %v", err)
		}
	}

	mnt, ok := env.mounter.Mounts()[env.target]
	if !ok || mnt.Source != env.device(portal1) {
		t.Errorf("target mount = %+v, %v, want the device %s", mnt, ok, env.device(portal1))
	}

	fi, err := os.Stat(env.target)
	if err != nil || fi.IsDir() {
		t.Errorf("target = %v, %v, want a file", fi, err)
	}

	_, err = env.node.NodeUnpublishVolume(t.Context(), &csi.NodeUnpublishVolumeRequest{
		VolumeId: volumeID, TargetPath: env.target,
	})
	if err != nil {
		t.Fatalf("NodeUnpublishVolume() error = %v", err)
	}

	if _, err = os.Stat(env.target); !os.IsNotExist(err) {
		t.Errorf("target file remains: %v", err)
	}

	_, err = env.node.NodeUnstageVolume(t.Context(), &csi.NodeUnstageVolumeRequest{
		VolumeId: volumeID, StagingTargetPath: env.staging,
	})
	if err != nil {
		t.Fatalf("NodeUnstageVolume() error = %v", err)
	}

	if len(env.initiator.Sessions()) != 0 {
		t.Errorf("sessions remain: %v", env.initiator.Sessions())
	}
}

func TestNode_Block_PublishErrors(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		prepare func(*testing.T, *nodeEnv)
		want    codes.Code
	}{
		"not staged": {
			prepare: func(*testing.T, *nodeEnv) {},
			want:    codes.FailedPrecondition,
		},
		"device gone": {
			prepare: func(t *testing.T, e *nodeEnv) {
				t.Helper()
				e.stageBlock(t)

				if err := os.Remove(e.devicePath(portal1, targetIQN, 0)); err != nil {
					t.Fatal(err)
				}
			},
			want: codes.FailedPrecondition,
		},
		"mount fails": {
			prepare: func(t *testing.T, e *nodeEnv) {
				t.Helper()
				e.stageBlock(t)
				e.mounter.SetError(mounterfake.OpMountBlock, errors.New("injected"))
			},
			want: codes.Internal,
		},
		"mount check fails": {
			prepare: func(t *testing.T, e *nodeEnv) {
				t.Helper()
				e.stageBlock(t)
				e.mounter.SetError(mounterfake.OpIsMountPoint, errors.New("injected"))
			},
			want: codes.Internal,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			tt.prepare(t, env)

			_, err := env.node.NodePublishVolume(t.Context(), env.publishBlockRequest())
			wantCode(t, err, tt.want)
		})
	}
}
