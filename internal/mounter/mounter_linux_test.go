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
