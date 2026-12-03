package stage_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const volumeID = "winsrv01/default/pvc-1"

func TestStore(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "volumes")
	s := stage.NewStore(dir)
	info := stage.Info{
		VolumeID:  volumeID,
		TargetIQN: "iqn.1991-05.com.microsoft:winsrv01-pvc-1-target",
		Portals:   []string{"192.0.2.10:3260"},
	}

	if _, err := s.Load(volumeID); !errors.Is(err, stage.ErrNotFound) {
		t.Errorf("Load() before Save() error = %v, want ErrNotFound", err)
	}

	for range 2 {
		if err := s.Save(info); err != nil {
			t.Fatalf("Save() error = %v", err)
		}
	}

	got, err := s.Load(volumeID)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	info.Version = 1
	if diff := cmp.Diff(info, got); diff != "" {
		t.Errorf("Load() mismatch (-want +got):\n%s", diff)
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("stage directory = %v, %v, want exactly one file", entries, err)
	}

	for range 2 {
		if err = s.Delete(volumeID); err != nil {
			t.Errorf("Delete() error = %v", err)
		}
	}

	if _, err = s.Load(volumeID); !errors.Is(err, stage.ErrNotFound) {
		t.Errorf("Load() after Delete() error = %v, want ErrNotFound", err)
	}
}

// TestStore_ReadsVersion1 pins the on-disk format that earlier releases wrote.
func TestStore_ReadsVersion1(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s := stage.NewStore(dir)

	err := s.Save(stage.Info{VolumeID: volumeID})
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	v1 := `{"version":1,"volumeId":"winsrv01/default/pvc-1","targetIqn":"iqn.x:t","portals":["192.0.2.10:3260"],"lun":0}`

	err = os.WriteFile(filepath.Join(dir, entries[0].Name()), []byte(v1), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.Load(volumeID)
	if err != nil || got.TargetIQN != "iqn.x:t" || len(got.Portals) != 1 {
		t.Errorf("Load(v1) = %+v, %v", got, err)
	}
}

func TestStore_Errors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s := stage.NewStore(dir)

	err := s.Save(stage.Info{VolumeID: volumeID})
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(dir, entries[0].Name()), []byte("{"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.Load(volumeID); err == nil || errors.Is(err, stage.ErrNotFound) {
		t.Errorf("Load(corrupt) error = %v, want a decode error", err)
	}

	file := filepath.Join(t.TempDir(), "file")

	err = os.WriteFile(file, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err = stage.NewStore(filepath.Join(file, "sub")).Save(stage.Info{VolumeID: volumeID}); err == nil {
		t.Error("Save() under a file succeeded")
	}
}
