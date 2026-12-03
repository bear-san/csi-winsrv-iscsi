package driver

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const blockTargetPerm = 0o600

// errNotAttached is returned when no portal of a staged volume has its LUN device.
var errNotAttached = errors.New("the LUN is not attached")

// publishBlock bind-mounts the LUN device onto a file at target, which is how kubelet exposes a raw block volume.
func (n *Node) publishBlock(volumeID, target string, readOnly bool) error {
	info, err := n.store.Load(volumeID)
	if errors.Is(err, stage.ErrNotFound) {
		return status.Errorf(codes.FailedPrecondition, "volume %s is not staged", volumeID)
	}

	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	_, device, err := n.findDevice(info)
	if errors.Is(err, errNotAttached) {
		return status.Errorf(codes.FailedPrecondition, "volume %s: %v", volumeID, err)
	}

	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	mounted, err := n.mounter.IsMountPoint(target)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	if mounted {
		return nil
	}

	err = createFile(target)
	if err != nil {
		return status.Errorf(codes.Internal, "create target path: %v", err)
	}

	err = n.mounter.MountBlock(device, target, readOnly)
	if err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	return nil
}

// findDevice returns the portal the volume is logged in through and the resolved device of its LUN.
func (n *Node) findDevice(info stage.Info) (string, string, error) {
	for _, portal := range info.Portals {
		path := n.cfg.DevicePath(portal, info.TargetIQN, info.LUN)

		device, err := filepath.EvalSymlinks(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return "", "", fmt.Errorf("resolve %s: %w", path, err)
		}

		return portal, device, nil
	}

	return "", "", fmt.Errorf("%w: %s", errNotAttached, info.TargetIQN)
}

func createFile(path string) error {
	err := os.MkdirAll(filepath.Dir(path), mountDirPerm)
	if err != nil {
		return fmt.Errorf("create parent of %s: %w", path, err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, blockTargetPerm)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	return f.Close()
}
