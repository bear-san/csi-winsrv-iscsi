package fake_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter/fake"
)

func mkdir(t *testing.T, name string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), name)

	err := os.Mkdir(dir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestMounter_Lifecycle(t *testing.T) {
	t.Parallel()

	m := fake.New()
	staging, target := mkdir(t, "staging"), mkdir(t, "target")

	if err := m.FormatAndMount("/dev/sdb", staging, "ext4", []string{"noatime"}); err != nil {
		t.Fatalf("FormatAndMount() error = %v", err)
	}

	if m.Formatted("/dev/sdb") != "ext4" {
		t.Error("device was not formatted")
	}

	if err := m.BindMount(staging, target, true); err != nil {
		t.Fatalf("BindMount() error = %v", err)
	}

	if ok, err := m.IsMountPoint(target); err != nil || !ok {
		t.Errorf("IsMountPoint(target) = %v, %v", ok, err)
	}

	if dev, err := m.MountedDevice(staging); err != nil || dev != "/dev/sdb" {
		t.Errorf("MountedDevice() = %q, %v", dev, err)
	}

	if !m.Mounts()[target].ReadOnly {
		t.Error("bind mount is not read-only")
	}

	if err := m.CleanupMountPoint(target); err != nil {
		t.Fatalf("CleanupMountPoint() error = %v", err)
	}

	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target remains: %v", err)
	}

	if err := m.Unmount(staging); err != nil {
		t.Fatalf("Unmount() error = %v", err)
	}

	if err := m.Unmount(staging); !errors.Is(err, fake.ErrNotMounted) {
		t.Errorf("second Unmount() error = %v, want ErrNotMounted", err)
	}

	if _, err := m.MountedDevice(staging); !errors.Is(err, fake.ErrNotMounted) {
		t.Errorf("MountedDevice() after unmount error = %v, want ErrNotMounted", err)
	}
}

func TestMounter_Errors(t *testing.T) {
	t.Parallel()

	m := fake.New()
	dir := mkdir(t, "d")

	if err := m.FormatAndMount("/dev/sdb", filepath.Join(dir, "missing"), "ext4", nil); err == nil {
		t.Error("FormatAndMount() onto a missing target succeeded")
	}

	if err := m.BindMount(dir, mkdir(t, "t"), false); !errors.Is(err, fake.ErrNotMounted) {
		t.Errorf("BindMount() of an unmounted source error = %v, want ErrNotMounted", err)
	}

	if err := m.FormatAndMount("/dev/sdb", dir, "ext4", nil); err != nil {
		t.Fatal(err)
	}

	if err := m.FormatAndMount("/dev/sdb", dir, "xfs", nil); err == nil {
		t.Error("FormatAndMount() reformatted a device with another file system")
	}

	injected := errors.New("injected")

	for _, op := range []fake.Op{
		fake.OpIsMountPoint, fake.OpFormatAndMount, fake.OpBindMount,
		fake.OpUnmount, fake.OpCleanupMountPoint, fake.OpMountedDevice,
	} {
		m.SetError(op, injected)
	}

	errs := []error{
		m.FormatAndMount("/dev/sdc", dir, "ext4", nil),
		m.BindMount(dir, dir, false),
		m.Unmount(dir),
		m.CleanupMountPoint(dir),
	}

	_, err := m.IsMountPoint(dir)
	errs = append(errs, err)
	_, err = m.MountedDevice(dir)
	errs = append(errs, err)

	for i, e := range errs {
		if !errors.Is(e, injected) {
			t.Errorf("operation %d error = %v, want the injected error", i, e)
		}
	}
}

func TestMounter_Block(t *testing.T) {
	t.Parallel()

	m := fake.New()
	target := filepath.Join(t.TempDir(), "block")

	if err := m.MountBlock("/dev/sdb", target, false); err == nil {
		t.Error("MountBlock() onto a missing target succeeded")
	}

	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := m.MountBlock("/dev/sdb", target, true); err != nil {
		t.Fatalf("MountBlock() error = %v", err)
	}

	if got := m.Mounts()[target]; got.Source != "/dev/sdb" || !got.ReadOnly {
		t.Errorf("mount = %+v", got)
	}

	size, err := m.DeviceSize(t.Context(), target)
	if err != nil || size != fake.DefaultDeviceSize {
		t.Errorf("DeviceSize(unset) = %d, %v, want the default", size, err)
	}

	m.SetDeviceSize("/dev/sdb", 1<<30)

	if size, err = m.DeviceSize(t.Context(), target); err != nil || size != 1<<30 {
		t.Errorf("DeviceSize(bind mount) = %d, %v, want the size of its device", size, err)
	}
}

func TestMounter_ResizeAndStats(t *testing.T) {
	t.Parallel()

	m := fake.New()
	dir := mkdir(t, "staging")

	if err := m.ResizeFS("/dev/sdb", dir); err != nil || m.Resized("/dev/sdb") != dir {
		t.Errorf("ResizeFS() = %v, Resized() = %q", err, m.Resized("/dev/sdb"))
	}

	st, err := m.FilesystemStats(dir)
	if err != nil || st != fake.DefaultStats() {
		t.Errorf("FilesystemStats() = %+v, %v", st, err)
	}

	if _, err = m.FilesystemStats(filepath.Join(dir, "missing")); err == nil {
		t.Error("FilesystemStats() of a missing path succeeded")
	}

	injected := errors.New("injected")
	for _, op := range []fake.Op{fake.OpResizeFS, fake.OpFilesystemStats, fake.OpDeviceSize} {
		m.SetError(op, injected)
	}

	if err = m.ResizeFS("/dev/sdb", dir); !errors.Is(err, injected) {
		t.Errorf("ResizeFS() error = %v", err)
	}

	if _, err = m.FilesystemStats(dir); !errors.Is(err, injected) {
		t.Errorf("FilesystemStats() error = %v", err)
	}

	if _, err = m.DeviceSize(t.Context(), "/dev/sdb"); !errors.Is(err, injected) {
		t.Errorf("DeviceSize() error = %v", err)
	}
}
