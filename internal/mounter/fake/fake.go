// Package fake provides an in-memory mounter for node tests.
package fake

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"sync"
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
)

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
	errors    map[Op]error
}

// New returns a Mounter.
func New() *Mounter {
	return &Mounter{
		mounts:    make(map[string]Mount),
		formatted: make(map[string]string),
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
