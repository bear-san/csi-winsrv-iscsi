package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi"
	"github.com/bear-san/csi-winsrv-iscsi/internal/keylock"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter"
	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const (
	defaultDeviceTimeout = 30 * time.Second
	defaultPollInterval  = 500 * time.Millisecond
	mountDirPerm         = 0o750
)

// Initiator logs in to and out of iSCSI targets.
type Initiator interface {
	// Login logs in with CHAP as auth says; the zero Auth logs in without it.
	Login(ctx context.Context, target, portal string, auth chap.Auth) error
	Logout(ctx context.Context, target, portal string) error
	Rescan(ctx context.Context, target, portal string) error
}

// Mounter formats and mounts devices.
type Mounter interface {
	IsMountPoint(path string) (bool, error)
	FormatAndMount(device, target, fsType string, options []string) error
	BindMount(source, target string, readOnly bool) error
	Unmount(target string) error
	CleanupMountPoint(target string) error
	MountedDevice(path string) (string, error)
	MountBlock(device, target string, readOnly bool) error
	DeviceSize(ctx context.Context, path string) (int64, error)
	ResizeFS(device, path string) error
	FilesystemStats(path string) (mounter.Stats, error)
}

// StageStore persists the connection of staged volumes.
type StageStore interface {
	Save(info stage.Info) error
	Load(volumeID string) (stage.Info, error)
	Delete(volumeID string) error
}

// NodeConfig configures a [Node].
type NodeConfig struct {
	// NodeID is the initiator name of this node.
	NodeID string
	// DevicePath returns where the LUN appears after a login. Defaults to its udev link under
	// /dev/disk/by-path; tests replace it because those names are not valid file names everywhere.
	DevicePath func(portal, target string, lun uint32) string
	// DeviceTimeout bounds the wait for the LUN to appear after a login. Defaults to 30 seconds.
	DeviceTimeout time.Duration
	// PollInterval is how often the LUN is looked for. Defaults to 500 milliseconds.
	PollInterval time.Duration
}

// Node implements [csi.NodeServer].
type Node struct {
	csi.UnimplementedNodeServer

	cfg       NodeConfig
	initiator Initiator
	mounter   Mounter
	store     StageStore
	locks     keylock.Set
}

var _ csi.NodeServer = (*Node)(nil)

// NewNode returns a Node.
func NewNode(cfg NodeConfig, initiator Initiator, mounter Mounter, store StageStore) *Node {
	if cfg.DevicePath == nil {
		cfg.DevicePath = func(portal, target string, lun uint32) string {
			return iscsi.DevicePath(iscsi.DefaultByPathDir, portal, target, lun)
		}
	}

	if cfg.DeviceTimeout <= 0 {
		cfg.DeviceTimeout = defaultDeviceTimeout
	}

	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}

	return &Node{cfg: cfg, initiator: initiator, mounter: mounter, store: store}
}

// NodeStageVolume implements [csi.NodeServer].
func (n *Node) NodeStageVolume(
	ctx context.Context,
	req *csi.NodeStageVolumeRequest,
) (*csi.NodeStageVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetStagingTargetPath(), "staging target path")
	}

	if err == nil {
		err = validateCapability(req.GetVolumeCapability())
	}

	if err != nil {
		return nil, err
	}

	info, err := parsePublishContext(req.GetVolumeId(), req.GetPublishContext())
	if err != nil {
		return nil, err
	}

	// The credentials stay out of the stage information: logout and rescan do not need them, and kubelet
	// passes them again when it stages the volume after a reboot.
	auth, err := chap.FromSecrets(req.GetSecrets())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "secrets: %v", err)
	}

	release, ok := n.locks.TryLock(req.GetVolumeId())
	if !ok {
		return nil, abortedError(req.GetVolumeId())
	}
	defer release()

	// Saved before logging in, so that NodeUnstageVolume can log out even if staging fails halfway.
	err = n.store.Save(info)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "save stage information: %v", err)
	}

	device, err := n.attach(ctx, info, auth)
	if err != nil {
		return nil, err
	}

	// A raw block volume is used through the device itself, so staging ends with the login.
	if isBlock(req.GetVolumeCapability()) {
		return &csi.NodeStageVolumeResponse{}, nil
	}

	err = n.mountStaging(device, req.GetStagingTargetPath(), req.GetVolumeCapability())
	if err != nil {
		return nil, err
	}

	return &csi.NodeStageVolumeResponse{}, nil
}

// attach logs in through the first portal that works and returns the resolved device of the LUN.
// Portals are tried one at a time because logging in through several would create one disk per session
// without multipath.
func (n *Node) attach(ctx context.Context, info stage.Info, auth chap.Auth) (string, error) {
	var errs []error

	for _, portal := range info.Portals {
		err := n.initiator.Login(ctx, info.TargetIQN, portal, auth)
		if err != nil {
			errs = append(errs, fmt.Errorf("portal %s: %w", portal, err))

			continue
		}

		path := n.cfg.DevicePath(portal, info.TargetIQN, info.LUN)

		err = n.waitForDevice(ctx, path)
		if err != nil {
			return "", err
		}

		device, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", status.Errorf(codes.Internal, "resolve %s: %v", path, err)
		}

		return device, nil
	}

	return "", status.Errorf(codes.Unavailable, "log in to %s: %v", info.TargetIQN, errors.Join(errs...))
}

func (n *Node) waitForDevice(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.DeviceTimeout)
	defer cancel()

	ticker := time.NewTicker(n.cfg.PollInterval)
	defer ticker.Stop()

	for {
		_, err := os.Stat(path)
		if err == nil {
			return nil
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return status.Errorf(codes.Internal, "check %s: %v", path, err)
		}

		select {
		case <-ctx.Done():
			return status.Errorf(codes.DeadlineExceeded, "%s did not appear: %v", path, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (n *Node) mountStaging(device, staging string, c *csi.VolumeCapability) error {
	mounted, err := n.mounter.IsMountPoint(staging)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	if mounted {
		current, devErr := n.mounter.MountedDevice(staging)
		if devErr != nil {
			return status.Errorf(codes.Internal, "%v", devErr)
		}

		if current != device {
			return status.Errorf(
				codes.FailedPrecondition,
				"%s already has %s mounted, not %s",
				staging,
				current,
				device,
			)
		}

		return nil
	}

	err = os.MkdirAll(staging, mountDirPerm)
	if err != nil {
		return status.Errorf(codes.Internal, "create staging path: %v", err)
	}

	err = n.mounter.FormatAndMount(device, staging, fsTypeOf(c), c.GetMount().GetMountFlags())
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	return nil
}

// NodeUnstageVolume implements [csi.NodeServer].
func (n *Node) NodeUnstageVolume(
	ctx context.Context, req *csi.NodeUnstageVolumeRequest,
) (*csi.NodeUnstageVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetStagingTargetPath(), "staging target path")
	}

	if err != nil {
		return nil, err
	}

	release, ok := n.locks.TryLock(req.GetVolumeId())
	if !ok {
		return nil, abortedError(req.GetVolumeId())
	}
	defer release()

	info, err := n.store.Load(req.GetVolumeId())
	if err != nil && !errors.Is(err, stage.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	mounted, err := n.mounter.IsMountPoint(req.GetStagingTargetPath())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	if mounted {
		err = n.mounter.Unmount(req.GetStagingTargetPath())
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
	}

	for _, portal := range info.Portals {
		err = n.initiator.Logout(ctx, info.TargetIQN, portal)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "log out of %s through %s: %v", info.TargetIQN, portal, err)
		}
	}

	err = n.store.Delete(req.GetVolumeId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	return &csi.NodeUnstageVolumeResponse{}, nil
}

// NodePublishVolume implements [csi.NodeServer].
func (n *Node) NodePublishVolume(
	_ context.Context, req *csi.NodePublishVolumeRequest,
) (*csi.NodePublishVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetStagingTargetPath(), "staging target path")
	}

	if err == nil {
		err = requireField(req.GetTargetPath(), "target path")
	}

	if err == nil {
		err = validateCapability(req.GetVolumeCapability())
	}

	if err != nil {
		return nil, err
	}

	release, ok := n.locks.TryLock(req.GetVolumeId())
	if !ok {
		return nil, abortedError(req.GetVolumeId())
	}
	defer release()

	readOnly := req.GetReadonly() || isReadOnly(req.GetVolumeCapability())

	if isBlock(req.GetVolumeCapability()) {
		err = n.publishBlock(req.GetVolumeId(), req.GetTargetPath(), readOnly)
	} else {
		err = n.bindTarget(req.GetStagingTargetPath(), req.GetTargetPath(), readOnly)
	}

	if err != nil {
		return nil, err
	}

	return &csi.NodePublishVolumeResponse{}, nil
}

func (n *Node) bindTarget(staging, target string, readOnly bool) error {
	staged, err := n.mounter.IsMountPoint(staging)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	if !staged {
		return status.Errorf(codes.FailedPrecondition, "volume is not staged at %s", staging)
	}

	mounted, err := n.mounter.IsMountPoint(target)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	if mounted {
		return nil
	}

	err = os.MkdirAll(target, mountDirPerm)
	if err != nil {
		return status.Errorf(codes.Internal, "create target path: %v", err)
	}

	err = n.mounter.BindMount(staging, target, readOnly)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	return nil
}

// NodeUnpublishVolume implements [csi.NodeServer]. The target path is removed as the CSI spec requires.
func (n *Node) NodeUnpublishVolume(
	_ context.Context, req *csi.NodeUnpublishVolumeRequest,
) (*csi.NodeUnpublishVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetTargetPath(), "target path")
	}

	if err != nil {
		return nil, err
	}

	release, ok := n.locks.TryLock(req.GetVolumeId())
	if !ok {
		return nil, abortedError(req.GetVolumeId())
	}
	defer release()

	err = n.mounter.CleanupMountPoint(req.GetTargetPath())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	return &csi.NodeUnpublishVolumeResponse{}, nil
}

// NodeGetCapabilities implements [csi.NodeServer].
func (n *Node) NodeGetCapabilities(
	context.Context, *csi.NodeGetCapabilitiesRequest,
) (*csi.NodeGetCapabilitiesResponse, error) {
	types := []csi.NodeServiceCapability_RPC_Type{
		csi.NodeServiceCapability_RPC_STAGE_UNSTAGE_VOLUME,
		csi.NodeServiceCapability_RPC_EXPAND_VOLUME,
		csi.NodeServiceCapability_RPC_GET_VOLUME_STATS,
	}

	resp := &csi.NodeGetCapabilitiesResponse{}
	for _, t := range types {
		resp.Capabilities = append(resp.Capabilities, &csi.NodeServiceCapability{
			Type: &csi.NodeServiceCapability_Rpc{Rpc: &csi.NodeServiceCapability_RPC{Type: t}},
		})
	}

	return resp, nil
}

// NodeGetInfo implements [csi.NodeServer].
func (n *Node) NodeGetInfo(context.Context, *csi.NodeGetInfoRequest) (*csi.NodeGetInfoResponse, error) {
	return &csi.NodeGetInfoResponse{NodeId: n.cfg.NodeID}, nil
}

func parsePublishContext(volumeID string, pc map[string]string) (stage.Info, error) {
	target := pc[PublishTargetIQN]
	if target == "" {
		return stage.Info{}, status.Errorf(codes.InvalidArgument, "publish context %s is required", PublishTargetIQN)
	}

	var portals []string

	for p := range strings.SplitSeq(pc[PublishPortals], portalSeparator) {
		host, _, err := net.SplitHostPort(p)
		// The device link under /dev/disk/by-path names the portal by IP address.
		if err != nil || net.ParseIP(host) == nil {
			return stage.Info{}, status.Errorf(
				codes.InvalidArgument,
				"publish context %s: invalid portal %q",
				PublishPortals,
				p,
			)
		}

		portals = append(portals, p)
	}

	lun, err := strconv.ParseUint(pc[PublishLUN], 10, 32)
	if err != nil {
		return stage.Info{}, status.Errorf(codes.InvalidArgument, "publish context %s: %v", PublishLUN, err)
	}

	return stage.Info{VolumeID: volumeID, TargetIQN: target, Portals: portals, LUN: uint32(lun)}, nil
}
