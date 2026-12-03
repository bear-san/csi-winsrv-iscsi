package keylock_test

import (
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/keylock"
)

func TestSet_TryLock(t *testing.T) {
	t.Parallel()

	var s keylock.Set

	release, ok := s.TryLock("a")
	if !ok {
		t.Fatal("TryLock(a) = false on a free key")
	}

	if _, ok = s.TryLock("a"); ok {
		t.Error("TryLock(a) = true while held")
	}

	releaseB, ok := s.TryLock("b")
	if !ok {
		t.Error("TryLock(b) = false, want keys to be independent")
	}

	release()
	releaseB()

	if _, ok = s.TryLock("a"); !ok {
		t.Error("TryLock(a) = false after release")
	}
}
