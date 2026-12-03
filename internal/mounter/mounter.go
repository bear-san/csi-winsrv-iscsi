// Package mounter formats and mounts volumes on the node through k8s.io/mount-utils.
package mounter

import (
	"errors"
	"fmt"
	"io/fs"

	mount "k8s.io/mount-utils"
	utilexec "k8s.io/utils/exec"
)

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
