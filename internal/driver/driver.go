// Package driver implements the CSI Identity, Controller, and Node services.
package driver

import (
	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Keys of the volume context and the publish context. They are persisted in PersistentVolumes and
// VolumeAttachments, so they must stay readable by later versions.
const (
	ContextBackend = "backend"
	ContextPool    = "pool"

	PublishTargetIQN = "targetIqn"
	PublishPortals   = "portals"
	PublishLUN       = "lun"
)

const (
	fsTypeExt4    = "ext4"
	fsTypeXFS     = "xfs"
	defaultFSType = fsTypeExt4
)

// supportedAccessMode accepts single-node modes only; the target is attached to one node at a time.
func supportedAccessMode(m csi.VolumeCapability_AccessMode_Mode) bool {
	return m == csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER ||
		m == csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY
}

func validateCapabilities(caps []*csi.VolumeCapability) error {
	if len(caps) == 0 {
		return status.Error(codes.InvalidArgument, "volume capabilities are required")
	}

	for _, c := range caps {
		err := validateCapability(c)
		if err != nil {
			return err
		}
	}

	return nil
}

func validateCapability(c *csi.VolumeCapability) error {
	if c == nil {
		return status.Error(codes.InvalidArgument, "volume capability is required")
	}

	if !supportedAccessMode(c.GetAccessMode().GetMode()) {
		return status.Errorf(codes.InvalidArgument, "access mode %s is not supported", c.GetAccessMode().GetMode())
	}

	if c.GetBlock() != nil {
		return nil
	}

	if c.GetMount() == nil {
		return status.Error(codes.InvalidArgument, "access type is required")
	}

	switch c.GetMount().GetFsType() {
	case "", fsTypeExt4, fsTypeXFS:
		return nil
	default:
		return status.Errorf(codes.InvalidArgument, "file system %q is not supported", c.GetMount().GetFsType())
	}
}

func fsTypeOf(c *csi.VolumeCapability) string {
	if t := c.GetMount().GetFsType(); t != "" {
		return t
	}

	return defaultFSType
}

func isBlock(c *csi.VolumeCapability) bool {
	return c.GetBlock() != nil
}

func isReadOnly(c *csi.VolumeCapability) bool {
	return c.GetAccessMode().GetMode() == csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY
}

func requireField(value, name string) error {
	if value == "" {
		return status.Errorf(codes.InvalidArgument, "%s is required", name)
	}

	return nil
}

func abortedError(key string) error {
	return status.Errorf(codes.Aborted, "an operation on %s is already in progress", key)
}
