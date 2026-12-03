package driver

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

// NodeExpandVolume implements [csi.NodeServer].
//
// The agent has already grown the virtual disk; the node rescans the session so that the kernel sees
// the new size and then grows the file system.
func (n *Node) NodeExpandVolume(
	ctx context.Context, req *csi.NodeExpandVolumeRequest,
) (*csi.NodeExpandVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetVolumePath(), "volume path")
	}

	if err == nil && req.GetVolumeCapability() != nil {
		err = validateCapability(req.GetVolumeCapability())
	}

	if err != nil {
		return nil, err
	}

	required := req.GetCapacityRange().GetRequiredBytes()
	if required < 0 || req.GetCapacityRange().GetLimitBytes() < 0 {
		return nil, status.Error(codes.InvalidArgument, "capacity must not be negative")
	}

	release, ok := n.locks.TryLock(req.GetVolumeId())
	if !ok {
		return nil, abortedError(req.GetVolumeId())
	}
	defer release()

	block, err := isBlockVolume(req.GetVolumeCapability(), req.GetVolumePath())
	if err != nil {
		return nil, err
	}

	info, err := n.store.Load(req.GetVolumeId())
	if errors.Is(err, stage.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "volume %s is not staged on this node", req.GetVolumeId())
	}

	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	size, device, err := n.rescan(ctx, info, required)
	if err != nil {
		return nil, err
	}

	if !block {
		path := req.GetStagingTargetPath()
		if path == "" {
			path = req.GetVolumePath()
		}

		err = n.mounter.ResizeFS(device, path)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
	}

	return &csi.NodeExpandVolumeResponse{CapacityBytes: size}, nil
}

// isBlockVolume falls back to the kind of volume path when the CO sends no capability, as the spec allows.
func isBlockVolume(c *csi.VolumeCapability, volumePath string) (bool, error) {
	if c != nil {
		return isBlock(c), nil
	}

	fi, err := os.Stat(volumePath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, status.Errorf(codes.NotFound, "volume path %s does not exist", volumePath)
	}

	if err != nil {
		return false, status.Errorf(codes.Internal, "%v", err)
	}

	return !fi.IsDir(), nil
}

// rescan makes the kernel re-read the LUN and waits until it reports at least required bytes.
func (n *Node) rescan(ctx context.Context, info stage.Info, required int64) (int64, string, error) {
	portal, device, err := n.findDevice(info)
	if errors.Is(err, errNotAttached) {
		return 0, "", status.Errorf(codes.FailedPrecondition, "volume %s: %v", info.VolumeID, err)
	}

	if err != nil {
		return 0, "", status.Errorf(codes.Internal, "%v", err)
	}

	err = n.initiator.Rescan(ctx, info.TargetIQN, portal)
	if err != nil {
		return 0, "", status.Errorf(codes.Internal, "rescan %s through %s: %v", info.TargetIQN, portal, err)
	}

	size, err := n.waitForSize(ctx, device, required)
	if err != nil {
		return 0, "", err
	}

	return size, device, nil
}

// waitForSize polls because the kernel updates the capacity asynchronously after a rescan.
func (n *Node) waitForSize(ctx context.Context, device string, required int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.DeviceTimeout)
	defer cancel()

	ticker := time.NewTicker(n.cfg.PollInterval)
	defer ticker.Stop()

	for {
		size, err := n.mounter.DeviceSize(ctx, device)
		if err != nil {
			return 0, status.Errorf(codes.Internal, "%v", err)
		}

		if size >= required {
			return size, nil
		}

		select {
		case <-ctx.Done():
			return 0, status.Errorf(codes.DeadlineExceeded,
				"%s still has %d bytes, want %d: %v", device, size, required, ctx.Err())
		case <-ticker.C:
		}
	}
}

// NodeGetVolumeStats implements [csi.NodeServer].
func (n *Node) NodeGetVolumeStats(
	ctx context.Context, req *csi.NodeGetVolumeStatsRequest,
) (*csi.NodeGetVolumeStatsResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetVolumePath(), "volume path")
	}

	if err != nil {
		return nil, err
	}

	fi, err := os.Stat(req.GetVolumePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, status.Errorf(codes.NotFound, "volume path %s does not exist", req.GetVolumePath())
	}

	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	if !fi.IsDir() {
		size, sizeErr := n.mounter.DeviceSize(ctx, req.GetVolumePath())
		if sizeErr != nil {
			return nil, status.Errorf(codes.Internal, "%v", sizeErr)
		}

		return &csi.NodeGetVolumeStatsResponse{Usage: []*csi.VolumeUsage{
			{Unit: csi.VolumeUsage_BYTES, Total: size},
		}}, nil
	}

	st, err := n.mounter.FilesystemStats(req.GetVolumePath())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}

	return &csi.NodeGetVolumeStatsResponse{Usage: []*csi.VolumeUsage{
		{Unit: csi.VolumeUsage_BYTES, Total: st.TotalBytes, Available: st.AvailableBytes, Used: st.UsedBytes},
		{Unit: csi.VolumeUsage_INODES, Total: st.TotalInodes, Available: st.FreeInodes, Used: st.UsedInodes},
	}}, nil
}
