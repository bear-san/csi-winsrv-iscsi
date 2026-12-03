// Package mounter formats and mounts volumes on the node through k8s.io/mount-utils.
package mounter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	mount "k8s.io/mount-utils"
	utilexec "k8s.io/utils/exec"
)

// Stats is the usage of a mounted file system.
type Stats struct {
	TotalBytes     int64
	AvailableBytes int64
	UsedBytes      int64
	TotalInodes    int64
	FreeInodes     int64
	UsedInodes     int64
}

// Mounter performs the mount operations of the node plugin.
type Mounter struct {
	m *mount.SafeFormatAndMount
}

// New returns a Mounter for the current host.
func New() *Mounter {
	return NewWith(mount.New(""), utilexec.New())
}

// NewWith returns a Mounter over the given mount interface and command executor.
func NewWith(m mount.Interface, exec utilexec.Interface) *Mounter {
	return &Mounter{m: &mount.SafeFormatAndMount{Interface: m, Exec: exec}}
}

// IsMountPoint reports whether path is a mount point. A missing path is not one.
func (m *Mounter) IsMountPoint(path string) (bool, error) {
	ok, err := m.m.Interface.IsMountPoint(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("check mount point %s: %w", path, err)
	}

	return ok, nil
}

// FormatAndMount mounts device at target, creating a file system first only if the device has none.
func (m *Mounter) FormatAndMount(device, target, fsType string, options []string) error {
	err := m.m.FormatAndMount(device, target, fsType, options)
	if err != nil {
		return fmt.Errorf("format and mount %s at %s: %w", device, target, err)
	}

	return nil
}

// BindMount bind-mounts source at target.
func (m *Mounter) BindMount(source, target string, readOnly bool) error {
	options := []string{"bind"}
	if readOnly {
		options = append(options, "ro")
	}

	err := m.m.Mount(source, target, "", options)
	if err != nil {
		return fmt.Errorf("bind mount %s at %s: %w", source, target, err)
	}

	return nil
}

// Unmount unmounts target.
func (m *Mounter) Unmount(target string) error {
	err := m.m.Unmount(target)
	if err != nil {
		return fmt.Errorf("unmount %s: %w", target, err)
	}

	return nil
}

// CleanupMountPoint unmounts target if it is mounted and removes it. A missing target is not an error.
func (m *Mounter) CleanupMountPoint(target string) error {
	// The extensive check is needed because target is a bind mount within the same file system.
	err := mount.CleanupMountPoint(target, m.m.Interface, true)
	if err != nil {
		return fmt.Errorf("clean up %s: %w", target, err)
	}

	return nil
}

// MountedDevice returns the device mounted at path.
func (m *Mounter) MountedDevice(path string) (string, error) {
	dev, _, err := mount.GetDeviceNameFromMount(m.m.Interface, path)
	if err != nil {
		return "", fmt.Errorf("find device mounted at %s: %w", path, err)
	}

	return dev, nil
}

// MountBlock bind-mounts the block device at target, which must be an existing file.
func (m *Mounter) MountBlock(device, target string, readOnly bool) error {
	return m.BindMount(device, target, readOnly)
}

// DeviceSize returns the size of the block device at path in bytes.
func (m *Mounter) DeviceSize(ctx context.Context, path string) (int64, error) {
	out, err := m.m.Exec.CommandContext(ctx, "blockdev", "--getsize64", path).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("blockdev %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}

	size, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse size of %s: %w", path, err)
	}

	return size, nil
}

// ResizeFS grows the file system on device, mounted at path, to fill the device.
func (m *Mounter) ResizeFS(device, path string) error {
	_, err := mount.NewResizeFs(m.m.Exec).Resize(device, path)
	if err != nil {
		return fmt.Errorf("resize file system on %s: %w", device, err)
	}

	return nil
}
