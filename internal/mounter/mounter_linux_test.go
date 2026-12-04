package mounter_test

import (
	"testing"

	mount "k8s.io/mount-utils"
	"k8s.io/utils/exec"
	testingexec "k8s.io/utils/exec/testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter"
)

// blkidUnformatted is the exit status of blkid for a device without a file system.
const blkidUnformatted = 2

func script(out string, err error) testingexec.FakeCommandAction {
	return func(cmd string, args ...string) exec.Cmd {
		c := &testingexec.FakeCmd{
			CombinedOutputScript: []testingexec.FakeAction{
				func() ([]byte, []byte, error) { return []byte(out), nil, err },
			},
		}

		return testingexec.InitFakeCmd(c, cmd, args...)
	}
}

func TestMounter_FormatAndMount(t *testing.T) {
	t.Parallel()

	fe := &testingexec.FakeExec{CommandScript: []testingexec.FakeCommandAction{
		script("", &testingexec.FakeExitError{Status: blkidUnformatted}),
		script("", nil),
	}}
	fm := mount.NewFakeMounter(nil)
	m := mounter.NewWith(fm, fe)

	err := m.FormatAndMount("/dev/sdb", "/staging", "ext4", []string{"noatime"})
	if err != nil {
		t.Fatalf("FormatAndMount() error = %v", err)
	}

	if fe.CommandCalls != 2 {
		t.Errorf("ran %d commands, want blkid and mkfs", fe.CommandCalls)
	}

	mps, _ := fm.List()
	if len(mps) != 1 || mps[0].Device != "/dev/sdb" || mps[0].Type != "ext4" {
		t.Errorf("mounts = %+v", mps)
	}
}

func TestMounter_FormatAndMount_Error(t *testing.T) {
	t.Parallel()

	fe := &testingexec.FakeExec{CommandScript: []testingexec.FakeCommandAction{
		script("", &testingexec.FakeExitError{Status: blkidUnformatted}),
		script("mkfs failed", &testingexec.FakeExitError{Status: 1}),
	}}

	err := mounter.NewWith(mount.NewFakeMounter(nil), fe).FormatAndMount("/dev/sdb", "/staging", "ext4", nil)
	if err == nil {
		t.Error("FormatAndMount() succeeded although mkfs failed")
	}
}

func TestMounter_DeviceSize(t *testing.T) {
	t.Parallel()

	fe := &testingexec.FakeExec{CommandScript: []testingexec.FakeCommandAction{script("2147483648\n", nil)}}

	size, err := mounter.NewWith(mount.NewFakeMounter(nil), fe).DeviceSize(t.Context(), "/dev/sdb")
	if err != nil || size != 2<<30 {
		t.Errorf("DeviceSize() = %d, %v, want %d", size, err, 2<<30)
	}
}

func TestMounter_DeviceSize_Errors(t *testing.T) {
	t.Parallel()

	tests := map[string]testingexec.FakeCommandAction{
		"blockdev fails": script("no such device", &testingexec.FakeExitError{Status: 1}),
		"garbage":        script("not a number", nil),
	}

	for name, action := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fe := &testingexec.FakeExec{CommandScript: []testingexec.FakeCommandAction{action}}

			_, err := mounter.NewWith(mount.NewFakeMounter(nil), fe).DeviceSize(t.Context(), "/dev/sdb")
			if err == nil {
				t.Error("DeviceSize() succeeded")
			}
		})
	}
}

func TestMounter_ResizeFS(t *testing.T) {
	t.Parallel()

	const blkidExt4 = "DEVNAME=/dev/sdb\nTYPE=ext4\n"

	tests := map[string]struct {
		resize  testingexec.FakeCommandAction
		wantErr bool
	}{
		"resized":         {resize: script("", nil)},
		"resize2fs fails": {resize: script("bad superblock", &testingexec.FakeExitError{Status: 1}), wantErr: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fe := &testingexec.FakeExec{
				CommandScript: []testingexec.FakeCommandAction{script(blkidExt4, nil), tt.resize},
			}

			err := mounter.NewWith(mount.NewFakeMounter(nil), fe).ResizeFS("/dev/sdb", "/staging")
			if (err != nil) != tt.wantErr || fe.CommandCalls != 2 {
				t.Errorf("ResizeFS() error = %v after %d commands, want error = %v after blkid and resize2fs",
					err, fe.CommandCalls, tt.wantErr)
			}
		})
	}
}

func TestMounter_FilesystemStats(t *testing.T) {
	t.Parallel()

	m := mounter.NewWith(mount.NewFakeMounter(nil), &testingexec.FakeExec{})

	st, err := m.FilesystemStats(t.TempDir())
	if err != nil {
		t.Fatalf("FilesystemStats() error = %v", err)
	}

	if st.TotalBytes <= 0 || st.AvailableBytes > st.TotalBytes || st.UsedBytes > st.TotalBytes {
		t.Errorf("FilesystemStats() = %+v", st)
	}

	if _, err = m.FilesystemStats("/nonexistent/path"); err == nil {
		t.Error("FilesystemStats() of a missing path succeeded")
	}
}
