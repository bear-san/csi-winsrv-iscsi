package mounter_test

import (
	"os"
	"path/filepath"
	"testing"

	mount "k8s.io/mount-utils"
	testingexec "k8s.io/utils/exec/testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter"
)

func newMounter(t *testing.T, mps ...mount.MountPoint) (*mounter.Mounter, *mount.FakeMounter) {
	t.Helper()

	fm := mount.NewFakeMounter(mps)

	return mounter.NewWith(fm, &testingexec.FakeExec{}), fm
}

func TestMounter_IsMountPoint(t *testing.T) {
	t.Parallel()

	dir := tempDir(t)
	mounted := filepath.Join(dir, "mounted")
	plain := filepath.Join(dir, "plain")

	for _, d := range []string{mounted, plain} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	m, _ := newMounter(t, mount.MountPoint{Device: "/dev/sdb", Path: mounted})

	tests := map[string]bool{mounted: true, plain: false, filepath.Join(dir, "missing"): false}

	for path, want := range tests {
		got, err := m.IsMountPoint(path)
		if err != nil || got != want {
			t.Errorf("IsMountPoint(%s) = %v, %v, want %v", path, got, err, want)
		}
	}
}

func TestMounter_BindMount(t *testing.T) {
	t.Parallel()

	m, fm := newMounter(t)

	if err := m.BindMount("/staging", "/target", true); err != nil {
		t.Fatalf("BindMount() error = %v", err)
	}

	mps, err := fm.List()
	if err != nil || len(mps) != 1 {
		t.Fatalf("List() = %v, %v", mps, err)
	}

	if mps[0].Device != "/staging" || mps[0].Path != "/target" || !containsAll(mps[0].Opts, "bind", "ro") {
		t.Errorf("mount = %+v, want a read-only bind mount", mps[0])
	}
}

func TestMounter_MountBlock(t *testing.T) {
	t.Parallel()

	m, fm := newMounter(t)
	if err := m.MountBlock("/dev/sdb", "/target", false); err != nil {
		t.Fatalf("MountBlock() error = %v", err)
	}

	mps, err := fm.List()
	if err != nil || len(mps) != 1 || mps[0].Device != "/dev/sdb" || !containsAll(mps[0].Opts, "bind") {
		t.Errorf("mounts = %+v, %v, want a bind mount of the device", mps, err)
	}
}

func TestMounter_UnmountAndDevice(t *testing.T) {
	t.Parallel()

	m, fm := newMounter(t, mount.MountPoint{Device: "/dev/sdb", Path: "/staging"})

	dev, err := m.MountedDevice("/staging")
	if err != nil || dev != "/dev/sdb" {
		t.Errorf("MountedDevice() = %q, %v, want /dev/sdb", dev, err)
	}

	if err = m.Unmount("/staging"); err != nil {
		t.Fatalf("Unmount() error = %v", err)
	}

	if mps, _ := fm.List(); len(mps) != 0 {
		t.Errorf("mounts remain after Unmount(): %v", mps)
	}
}

func TestMounter_CleanupMountPoint(t *testing.T) {
	t.Parallel()

	target := filepath.Join(tempDir(t), "target")
	if err := os.Mkdir(target, 0o750); err != nil {
		t.Fatal(err)
	}

	m, fm := newMounter(t, mount.MountPoint{Device: "/staging", Path: target})

	if err := m.CleanupMountPoint(target); err != nil {
		t.Fatalf("CleanupMountPoint() error = %v", err)
	}

	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target remains: %v", err)
	}

	if mps, _ := fm.List(); len(mps) != 0 {
		t.Errorf("mounts remain: %v", mps)
	}

	if err := m.CleanupMountPoint(target); err != nil {
		t.Errorf("CleanupMountPoint() of a missing path error = %v", err)
	}
}

// tempDir resolves symlinks because the fake mounter compares resolved paths (/var is /private/var on macOS).
func tempDir(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func containsAll(opts []string, want ...string) bool {
	for _, w := range want {
		found := false

		for _, o := range opts {
			if o == w {
				found = true
			}
		}

		if !found {
			return false
		}
	}

	return true
}
