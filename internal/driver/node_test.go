package driver_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
	initiatorfake "github.com/bear-san/csi-winsrv-iscsi/internal/iscsi/fake"
	mounterfake "github.com/bear-san/csi-winsrv-iscsi/internal/mounter/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const (
	targetIQN = "iqn.1991-05.com.microsoft:winsrv01-pvc-1-target"
	portal1   = "192.0.2.10:3260"
	portal2   = "192.0.2.11:3260"
)

// fakeDevicePath places LUN devices in dir under names that are valid on every OS, unlike by-path names,
// which contain colons.
func fakeDevicePath(dir string) func(portal, target string, lun uint32) string {
	r := strings.NewReplacer(":", "_", "[", "_", "]", "_")

	return func(portal, target string, lun uint32) string {
		return filepath.Join(dir, r.Replace(portal+"-"+target+"-"+strconv.FormatUint(uint64(lun), 10)))
	}
}

type nodeEnv struct {
	node       *driver.Node
	initiator  *initiatorfake.Initiator
	mounter    *mounterfake.Mounter
	store      *stage.Store
	devicePath func(portal, target string, lun uint32) string
	staging    string
	target     string
}

// newNode returns a node whose fake initiator creates the by-path device on login, as udev would.
func newNode(t *testing.T, createDevice bool) *nodeEnv {
	t.Helper()

	dir := t.TempDir()
	env := &nodeEnv{
		mounter: mounterfake.New(),
		store:   stage.NewStore(filepath.Join(dir, "stage")),
		staging: filepath.Join(dir, "staging"),
		target:  filepath.Join(dir, "pods", "target"),
	}

	devDir := filepath.Join(dir, "dev")
	env.devicePath = fakeDevicePath(devDir)

	err := os.Mkdir(devDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	env.initiator = initiatorfake.New(func(s initiatorfake.Session) {
		if !createDevice {
			return
		}

		writeErr := os.WriteFile(env.devicePath(s.Portal, s.Target, 0), nil, 0o600)
		if writeErr != nil {
			t.Errorf("create device: %v", writeErr)
		}
	})
	env.node = driver.NewNode(
		driver.NodeConfig{
			NodeID:        nodeA,
			DevicePath:    env.devicePath,
			DeviceTimeout: time.Second,
			PollInterval:  time.Millisecond,
		},
		env.initiator,
		env.mounter,
		env.store,
	)

	return env
}

func publishContext(portals string) map[string]string {
	return map[string]string{
		driver.PublishTargetIQN: targetIQN,
		driver.PublishPortals:   portals,
		driver.PublishLUN:       "0",
	}
}

func (e *nodeEnv) stageRequest() *csi.NodeStageVolumeRequest {
	return &csi.NodeStageVolumeRequest{
		VolumeId:          volumeID,
		StagingTargetPath: e.staging,
		VolumeCapability:  writer(),
		PublishContext:    publishContext(portal1),
	}
}

func (e *nodeEnv) stage(t *testing.T) {
	t.Helper()

	_, err := e.node.NodeStageVolume(t.Context(), e.stageRequest())
	if err != nil {
		t.Fatalf("NodeStageVolume() error = %v", err)
	}
}

func (e *nodeEnv) publishRequest(readOnly bool) *csi.NodePublishVolumeRequest {
	return &csi.NodePublishVolumeRequest{
		VolumeId:          volumeID,
		StagingTargetPath: e.staging,
		TargetPath:        e.target,
		VolumeCapability:  writer(),
		Readonly:          readOnly,
	}
}

func (e *nodeEnv) device(portal string) string {
	path, err := filepath.EvalSymlinks(e.devicePath(portal, targetIQN, 0))
	if err != nil {
		panic(err)
	}

	return path
}

func TestNode_NodeStageVolume(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)

	for range 2 {
		env.stage(t)
	}

	want := []initiatorfake.Session{{Target: targetIQN, Portal: portal1}}
	if diff := cmp.Diff(want, env.initiator.Sessions()); diff != "" {
		t.Errorf("sessions mismatch (-want +got):\n%s", diff)
	}

	mnt, ok := env.mounter.Mounts()[env.staging]
	if !ok || mnt.Source != env.device(portal1) || mnt.FSType != "ext4" {
		t.Errorf("staging mount = %+v, %v", mnt, ok)
	}

	info, err := env.store.Load(volumeID)
	if err != nil || info.TargetIQN != targetIQN || len(info.Portals) != 1 {
		t.Errorf("stage information = %+v, %v", info, err)
	}
}

func TestNode_NodeStageVolume_Chap(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	req := env.stageRequest()
	req.Secrets = map[string]string{
		chap.KeyUsername: "node", chap.KeyPassword: "secret-aaaaaa",
		chap.KeyUsernameIn: "target", chap.KeyPasswordIn: "secret-bbbbbb",
	}

	if _, err := env.node.NodeStageVolume(t.Context(), req); err != nil {
		t.Fatalf("NodeStageVolume() error = %v", err)
	}

	want := chap.Auth{
		Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"},
		Target:    chap.Credential{Username: "target", Secret: "secret-bbbbbb"},
	}
	if diff := cmp.Diff(want, env.initiator.Auth(targetIQN, portal1)); diff != "" {
		t.Errorf("login CHAP mismatch (-want +got):\n%s", diff)
	}

	stageDir := filepath.Join(filepath.Dir(env.staging), "stage")

	entries, err := os.ReadDir(stageDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("ReadDir(%s) = %v, %v", stageDir, entries, err)
	}

	for _, e := range entries {
		data, readErr := os.ReadFile(filepath.Join(stageDir, e.Name()))
		if readErr != nil {
			t.Fatal(readErr)
		}

		if strings.Contains(string(data), "secret-") {
			t.Errorf("stage information contains a CHAP secret: %s", data)
		}
	}
}

func TestNode_NodeStageVolume_InvalidSecrets(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	req := env.stageRequest()
	req.Secrets = map[string]string{chap.KeyUsername: "node"}

	_, err := env.node.NodeStageVolume(t.Context(), req)
	wantCode(t, err, codes.InvalidArgument)

	if len(env.initiator.Sessions()) != 0 {
		t.Errorf("sessions = %v, want none after a rejected request", env.initiator.Sessions())
	}

	if _, err = env.store.Load(volumeID); err == nil {
		t.Error("stage information was saved for a rejected request")
	}
}

func TestNode_NodeStageVolume_MountOptions(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	req := env.stageRequest()
	req.VolumeCapability = &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{
			FsType: "xfs", MountFlags: []string{"noatime"},
		}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}

	if _, err := env.node.NodeStageVolume(t.Context(), req); err != nil {
		t.Fatal(err)
	}

	mnt := env.mounter.Mounts()[env.staging]
	if mnt.FSType != "xfs" || len(mnt.Options) != 1 || mnt.Options[0] != "noatime" {
		t.Errorf("staging mount = %+v", mnt)
	}
}

func TestNode_NodeStageVolume_FallsBackToNextPortal(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.initiator.SetError(initiatorfake.OpLogin, func(s initiatorfake.Session) error {
		if s.Portal == portal1 {
			return errors.New("no route to host")
		}

		return nil
	})

	req := env.stageRequest()
	req.PublishContext = publishContext(portal1 + "," + portal2)

	if _, err := env.node.NodeStageVolume(t.Context(), req); err != nil {
		t.Fatalf("NodeStageVolume() error = %v", err)
	}

	if mnt := env.mounter.Mounts()[env.staging]; mnt.Source != env.device(portal2) {
		t.Errorf("staging mount = %+v, want the device of the second portal", mnt)
	}
}

func TestNode_NodeStageVolume_LoginFails(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.initiator.SetError(initiatorfake.OpLogin, func(initiatorfake.Session) error { return errors.New("refused") })

	_, err := env.node.NodeStageVolume(t.Context(), env.stageRequest())
	wantCode(t, err, codes.Unavailable)

	// The stage information must be kept so that NodeUnstageVolume can clean up.
	if _, err = env.store.Load(volumeID); err != nil {
		t.Errorf("stage information was not saved before the login: %v", err)
	}
}

func TestNode_NodeStageVolume_DeviceTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		env := newNode(t, false)

		_, err := env.node.NodeStageVolume(t.Context(), env.stageRequest())
		wantCode(t, err, codes.DeadlineExceeded)
	})
}

func TestNode_NodeStageVolume_OtherDeviceMounted(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)

	err := os.Mkdir(env.staging, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = env.mounter.FormatAndMount("/dev/sdz", env.staging, "ext4", nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = env.node.NodeStageVolume(t.Context(), env.stageRequest())
	wantCode(t, err, codes.FailedPrecondition)
}

func TestNode_NodeStageVolume_MounterErrors(t *testing.T) {
	t.Parallel()

	for _, op := range []mounterfake.Op{mounterfake.OpIsMountPoint, mounterfake.OpFormatAndMount} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			env.mounter.SetError(op, errors.New("injected"))

			_, err := env.node.NodeStageVolume(t.Context(), env.stageRequest())
			wantCode(t, err, codes.Internal)
		})
	}
}

func TestNode_NodeStageVolume_Invalid(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*csi.NodeStageVolumeRequest){
		"no volume ID":    func(r *csi.NodeStageVolumeRequest) { r.VolumeId = "" },
		"no staging path": func(r *csi.NodeStageVolumeRequest) { r.StagingTargetPath = "" },
		"no capability":   func(r *csi.NodeStageVolumeRequest) { r.VolumeCapability = nil },
		"no target":       func(r *csi.NodeStageVolumeRequest) { delete(r.GetPublishContext(), driver.PublishTargetIQN) },
		"no portals":      func(r *csi.NodeStageVolumeRequest) { delete(r.GetPublishContext(), driver.PublishPortals) },
		"hostname portal": func(r *csi.NodeStageVolumeRequest) { r.PublishContext[driver.PublishPortals] = "winsrv01:3260" },
		"no LUN":          func(r *csi.NodeStageVolumeRequest) { delete(r.GetPublishContext(), driver.PublishLUN) },
		"empty block":     func(r *csi.NodeStageVolumeRequest) { r.VolumeCapability.AccessType = &csi.VolumeCapability_Block{} },
		"no access type":  func(r *csi.NodeStageVolumeRequest) { r.VolumeCapability.AccessType = nil },
		"no publish ctx":  func(r *csi.NodeStageVolumeRequest) { r.PublishContext = nil },
		"negative LUN":    func(r *csi.NodeStageVolumeRequest) { r.PublishContext[driver.PublishLUN] = "-1" },
		"portal w/o port": func(r *csi.NodeStageVolumeRequest) { r.PublishContext[driver.PublishPortals] = "192.0.2.10" },
		"trailing portal": func(r *csi.NodeStageVolumeRequest) { r.PublishContext[driver.PublishPortals] = portal1 + "," },
		"unsupported mode": func(r *csi.NodeStageVolumeRequest) {
			r.VolumeCapability.AccessMode.Mode = csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			req := env.stageRequest()
			mutate(req)

			_, err := env.node.NodeStageVolume(t.Context(), req)
			wantCode(t, err, codes.InvalidArgument)

			if len(env.initiator.Sessions()) != 0 {
				t.Error("an invalid request logged in")
			}
		})
	}
}

func TestNode_NodeUnstageVolume(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.stage(t)

	for range 2 {
		_, err := env.node.NodeUnstageVolume(t.Context(), &csi.NodeUnstageVolumeRequest{
			VolumeId: volumeID, StagingTargetPath: env.staging,
		})
		if err != nil {
			t.Fatalf("NodeUnstageVolume() error = %v", err)
		}
	}

	if len(env.initiator.Sessions()) != 0 || len(env.mounter.Mounts()) != 0 {
		t.Errorf("sessions = %v, mounts = %v, want none", env.initiator.Sessions(), env.mounter.Mounts())
	}

	if _, err := env.store.Load(volumeID); !errors.Is(err, stage.ErrNotFound) {
		t.Errorf("stage information remains: %v", err)
	}
}

// TestNode_NodeUnstageVolume_AfterFailedStage logs out although staging failed after the login.
func TestNode_NodeUnstageVolume_AfterFailedStage(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.mounter.SetError(mounterfake.OpFormatAndMount, errors.New("mkfs failed"))

	if _, err := env.node.NodeStageVolume(t.Context(), env.stageRequest()); err == nil {
		t.Fatal("NodeStageVolume() succeeded")
	}

	_, err := env.node.NodeUnstageVolume(t.Context(), &csi.NodeUnstageVolumeRequest{
		VolumeId: volumeID, StagingTargetPath: env.staging,
	})
	if err != nil {
		t.Fatalf("NodeUnstageVolume() error = %v", err)
	}

	if len(env.initiator.Sessions()) != 0 {
		t.Errorf("sessions remain: %v", env.initiator.Sessions())
	}
}

func TestNode_NodeUnstageVolume_Errors(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		inject func(*nodeEnv)
		req    func(*nodeEnv) *csi.NodeUnstageVolumeRequest
		want   codes.Code
	}{
		"no volume ID": {
			req: func(e *nodeEnv) *csi.NodeUnstageVolumeRequest {
				return &csi.NodeUnstageVolumeRequest{StagingTargetPath: e.staging}
			},
			want: codes.InvalidArgument,
		},
		"no staging path": {
			req:  func(*nodeEnv) *csi.NodeUnstageVolumeRequest { return &csi.NodeUnstageVolumeRequest{VolumeId: volumeID} },
			want: codes.InvalidArgument,
		},
		"logout fails": {
			inject: func(e *nodeEnv) {
				e.initiator.SetError(
					initiatorfake.OpLogout,
					func(initiatorfake.Session) error { return errors.New("busy") },
				)
			},
			want: codes.Internal,
		},
		"unmount fails": {
			inject: func(e *nodeEnv) { e.mounter.SetError(mounterfake.OpUnmount, errors.New("busy")) },
			want:   codes.Internal,
		},
		"mount check fails": {
			inject: func(e *nodeEnv) { e.mounter.SetError(mounterfake.OpIsMountPoint, errors.New("io")) },
			want:   codes.Internal,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			env.stage(t)

			if tt.inject != nil {
				tt.inject(env)
			}

			req := &csi.NodeUnstageVolumeRequest{VolumeId: volumeID, StagingTargetPath: env.staging}
			if tt.req != nil {
				req = tt.req(env)
			}

			_, err := env.node.NodeUnstageVolume(t.Context(), req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestNode_NodePublishVolume(t *testing.T) {
	t.Parallel()

	for _, readOnly := range []bool{false, true} {
		env := newNode(t, true)
		env.stage(t)

		for range 2 {
			_, err := env.node.NodePublishVolume(t.Context(), env.publishRequest(readOnly))
			if err != nil {
				t.Fatalf("NodePublishVolume() error = %v", err)
			}
		}

		mnt, ok := env.mounter.Mounts()[env.target]
		if !ok || mnt.Source != env.staging || mnt.ReadOnly != readOnly {
			t.Errorf("target mount = %+v, %v, want a bind mount with read-only = %v", mnt, ok, readOnly)
		}
	}
}

func TestNode_NodePublishVolume_ReaderOnlyMode(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.stage(t)

	req := env.publishRequest(false)
	req.VolumeCapability = mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY, "")

	if _, err := env.node.NodePublishVolume(t.Context(), req); err != nil {
		t.Fatal(err)
	}

	if !env.mounter.Mounts()[env.target].ReadOnly {
		t.Error("a reader-only volume was published read-write")
	}
}

func TestNode_NodePublishVolume_Errors(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		mutate func(*csi.NodePublishVolumeRequest)
		inject func(*nodeEnv)
		skip   bool
		want   codes.Code
	}{
		"no volume ID": {
			mutate: func(r *csi.NodePublishVolumeRequest) { r.VolumeId = "" },
			want:   codes.InvalidArgument,
		},
		"no staging path": {
			mutate: func(r *csi.NodePublishVolumeRequest) { r.StagingTargetPath = "" },
			want:   codes.InvalidArgument,
		},
		"no target path": {
			mutate: func(r *csi.NodePublishVolumeRequest) { r.TargetPath = "" },
			want:   codes.InvalidArgument,
		},
		"no capability": {
			mutate: func(r *csi.NodePublishVolumeRequest) { r.VolumeCapability = nil },
			want:   codes.InvalidArgument,
		},
		"not staged": {skip: true, want: codes.FailedPrecondition},
		"bind fails": {
			inject: func(e *nodeEnv) { e.mounter.SetError(mounterfake.OpBindMount, errors.New("injected")) },
			want:   codes.Internal,
		},
		"mount check fails": {
			inject: func(e *nodeEnv) { e.mounter.SetError(mounterfake.OpIsMountPoint, errors.New("injected")) },
			want:   codes.Internal,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newNode(t, true)
			if !tt.skip {
				env.stage(t)
			}

			if tt.inject != nil {
				tt.inject(env)
			}

			req := env.publishRequest(false)
			if tt.mutate != nil {
				tt.mutate(req)
			}

			_, err := env.node.NodePublishVolume(t.Context(), req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestNode_NodeUnpublishVolume(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)
	env.stage(t)

	if _, err := env.node.NodePublishVolume(t.Context(), env.publishRequest(false)); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		_, err := env.node.NodeUnpublishVolume(t.Context(), &csi.NodeUnpublishVolumeRequest{
			VolumeId: volumeID, TargetPath: env.target,
		})
		if err != nil {
			t.Fatalf("NodeUnpublishVolume() error = %v", err)
		}
	}

	if _, ok := env.mounter.Mounts()[env.target]; ok {
		t.Error("target is still mounted")
	}

	if _, err := os.Stat(env.target); !os.IsNotExist(err) {
		t.Errorf("target path remains: %v", err)
	}
}

func TestNode_NodeUnpublishVolume_Errors(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)

	_, err := env.node.NodeUnpublishVolume(t.Context(), &csi.NodeUnpublishVolumeRequest{TargetPath: env.target})
	wantCode(t, err, codes.InvalidArgument)

	_, err = env.node.NodeUnpublishVolume(t.Context(), &csi.NodeUnpublishVolumeRequest{VolumeId: volumeID})
	wantCode(t, err, codes.InvalidArgument)

	env.mounter.SetError(mounterfake.OpCleanupMountPoint, errors.New("busy"))

	_, err = env.node.NodeUnpublishVolume(
		t.Context(),
		&csi.NodeUnpublishVolumeRequest{VolumeId: volumeID, TargetPath: env.target},
	)
	wantCode(t, err, codes.Internal)
}

func TestNode_Info(t *testing.T) {
	t.Parallel()

	env := newNode(t, true)

	info, err := env.node.NodeGetInfo(t.Context(), &csi.NodeGetInfoRequest{})
	if err != nil || info.GetNodeId() != nodeA {
		t.Errorf("NodeGetInfo() = %v, %v", info, err)
	}

	caps, err := env.node.NodeGetCapabilities(t.Context(), &csi.NodeGetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}

	var got []csi.NodeServiceCapability_RPC_Type
	for _, c := range caps.GetCapabilities() {
		got = append(got, c.GetRpc().GetType())
	}

	want := []csi.NodeServiceCapability_RPC_Type{
		csi.NodeServiceCapability_RPC_STAGE_UNSTAGE_VOLUME,
		csi.NodeServiceCapability_RPC_EXPAND_VOLUME,
		csi.NodeServiceCapability_RPC_GET_VOLUME_STATS,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("NodeGetCapabilities() mismatch (-want +got):\n%s", diff)
	}

	_, err = env.node.NodeGetVolumeHealth(t.Context(), &csi.NodeGetVolumeHealthRequest{})
	wantCode(t, err, codes.Unimplemented)
}

func TestNewNode_Defaults(t *testing.T) {
	t.Parallel()

	n := driver.NewNode(
		driver.NodeConfig{NodeID: nodeA},
		initiatorfake.New(nil),
		mounterfake.New(),
		stage.NewStore(t.TempDir()),
	)

	info, err := n.NodeGetInfo(t.Context(), &csi.NodeGetInfoRequest{})
	if err != nil || info.GetNodeId() != nodeA {
		t.Errorf("NodeGetInfo() = %v, %v", info, err)
	}
}
