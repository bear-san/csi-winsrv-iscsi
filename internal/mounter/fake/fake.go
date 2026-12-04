// Package fake provides an in-memory mounter for node tests.
package fake

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"sync"

	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter"
)

// Op names an operation for error injection.
type Op string

// Operations of the mounter.
const (
	OpIsMountPoint      Op = "IsMountPoint"
	OpFormatAndMount    Op = "FormatAndMount"
	OpBindMount         Op = "BindMount"
	OpUnmount           Op = "Unmount"
	OpCleanupMountPoint Op = "CleanupMountPoint"
	OpMountedDevice     Op = "MountedDevice"
	OpMountBlock        Op = "MountBlock"
	OpDeviceSize        Op = "DeviceSize"
	OpResizeFS          Op = "ResizeFS"
	OpFilesystemStats   Op = "FilesystemStats"
)

// DefaultDeviceSize is the size DeviceSize reports for a device without one set.
const DefaultDeviceSize = 1 << 40

// Usage that FilesystemStats reports.
const (
	statsTotalBytes = 10 << 30
	statsUsedBytes  = 2 << 30
	statsInodes     = 1000
	statsUsedInodes = 100
)

// DefaultStats returns what FilesystemStats reports.
func DefaultStats() mounter.Stats {
	return mounter.Stats{
		TotalBytes:     statsTotalBytes,
		AvailableBytes: statsTotalBytes - statsUsedBytes,
		UsedBytes:      statsUsedBytes,
		TotalInodes:    statsInodes,
		FreeInodes:     statsInodes - statsUsedInodes,
		UsedInodes:     statsUsedInodes,
	}
}

// ErrNotMounted is returned for an operation on a path that is not mounted.
var ErrNotMounted = errors.New("not mounted")

// Mount is a mounted file system.
type Mount struct {
	Source   string
	FSType   string
	Options  []string
	ReadOnly bool
}

// Mounter tracks mounts in memory. Targets must exist on disk, as with a real mount.
type Mounter struct {
	mu        sync.Mutex
	mounts    map[string]Mount
	formatted map[string]string
	sizes     map[string]int64
	resized   map[string]string
	errors    map[Op]error
}

// New returns a Mounter.
func New() *Mounter {
	return &Mounter{
		mounts:    make(map[string]Mount),
		formatted: make(map[string]string),
		sizes:     make(map[string]int64),
		resized:   make(map[string]string),
		errors:    make(map[Op]error),
	}
}

// SetError makes op fail with err until it is set to nil.
func (m *Mounter) SetError(op Op, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.errors[op] = err
}

// Mounts returns a copy of the mounts keyed by target.
func (m *Mounter) Mounts() map[string]Mount {
	m.mu.Lock()
	defer m.mu.Unlock()

	return maps.Clone(m.mounts)
}

// Formatted returns the file system created on device, or "".
func (m *Mounter) Formatted(device string) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.formatted[device]
}

// IsMountPoint reports whether path is mounted. A missing path is not.
func (m *Mounter) IsMountPoint(path string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpIsMountPoint]
	if err != nil {
		return false, err
	}

	_, ok := m.mounts[path]

	return ok, nil
}

// FormatAndMount formats device unless it already has a file system and mounts it at target.
func (m *Mounter) FormatAndMount(device, target, fsType string, options []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.check(OpFormatAndMount, target)
	if err != nil {
		return err
	}

	if existing, ok := m.formatted[device]; ok && existing != fsType {
		return fmt.Errorf("%s already has a %s file system", device, existing)
	}

	m.formatted[device] = fsType
	m.mounts[target] = Mount{Source: device, FSType: fsType, Options: options}

	return nil
}

// BindMount bind-mounts source at target.
func (m *Mounter) BindMount(source, target string, readOnly bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.check(OpBindMount, target)
	if err != nil {
		return err
	}

	if _, ok := m.mounts[source]; !ok {
		return fmt.Errorf("bind source %s: %w", source, ErrNotMounted)
	}

	m.mounts[target] = Mount{Source: source, ReadOnly: readOnly}

	return nil
}

// Unmount unmounts target.
func (m *Mounter) Unmount(target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpUnmount]
	if err != nil {
		return err
	}

	if _, ok := m.mounts[target]; !ok {
		return fmt.Errorf("%s: %w", target, ErrNotMounted)
	}

	delete(m.mounts, target)

	return nil
}

// CleanupMountPoint unmounts target if mounted and removes it.
func (m *Mounter) CleanupMountPoint(target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpCleanupMountPoint]
	if err != nil {
		return err
	}

	delete(m.mounts, target)

	err = os.Remove(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", target, err)
	}

	return nil
}

// MountedDevice returns the source mounted at path.
func (m *Mounter) MountedDevice(path string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpMountedDevice]
	if err != nil {
		return "", err
	}

	mnt, ok := m.mounts[path]
	if !ok {
		return "", fmt.Errorf("%s: %w", path, ErrNotMounted)
	}

	return mnt.Source, nil
}

// SetDeviceSize sets the size DeviceSize reports for device.
func (m *Mounter) SetDeviceSize(device string, size int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.sizes[device] = size
}

// Resized returns the path given to the last ResizeFS of device, or "".
func (m *Mounter) Resized(device string) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.resized[device]
}

// MountBlock bind-mounts device at target. Unlike BindMount, the source is a device, not a mount.
func (m *Mounter) MountBlock(device, target string, readOnly bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.check(OpMountBlock, target)
	if err != nil {
		return err
	}

	m.mounts[target] = Mount{Source: device, ReadOnly: readOnly}

	return nil
}

// DeviceSize returns the size set for device, or DefaultDeviceSize.
func (m *Mounter) DeviceSize(_ context.Context, device string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpDeviceSize]
	if err != nil {
		return 0, err
	}

	if size, ok := m.sizes[device]; ok {
		return size, nil
	}

	// A bind-mounted block device reports the size of its source.
	if mnt, ok := m.mounts[device]; ok {
		if size, sized := m.sizes[mnt.Source]; sized {
			return size, nil
		}
	}

	return DefaultDeviceSize, nil
}

// ResizeFS records that the file system on device was grown.
func (m *Mounter) ResizeFS(device, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpResizeFS]
	if err != nil {
		return err
	}

	m.resized[device] = path

	return nil
}

// FilesystemStats returns DefaultStats() for an existing path.
func (m *Mounter) FilesystemStats(path string) (mounter.Stats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	err := m.errors[OpFilesystemStats]
	if err != nil {
		return mounter.Stats{}, err
	}

	_, err = os.Stat(path)
	if err != nil {
		return mounter.Stats{}, fmt.Errorf("statfs: %w", err)
	}

	return DefaultStats(), nil
}

func (m *Mounter) check(op Op, target string) error {
	err := m.errors[op]
	if err != nil {
		return err
	}

	_, err = os.Stat(target)
	if err != nil {
		return fmt.Errorf("mount target: %w", err)
	}

	return nil
}
