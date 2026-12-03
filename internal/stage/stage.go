// Package stage persists what NodeUnstageVolume needs, because its request carries only the volume ID.
//
// The files survive driver upgrades, so later versions must keep reading what earlier versions wrote.
package stage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrNotFound is returned when no information is stored for a volume.
var ErrNotFound = errors.New("stage information not found")

const (
	currentVersion = 1
	dirPerm        = 0o750
	filePerm       = 0o600
)

// Info is the connection of a staged volume.
type Info struct {
	Version   int      `json:"version"`
	VolumeID  string   `json:"volumeId"`
	TargetIQN string   `json:"targetIqn"`
	Portals   []string `json:"portals"`
	LUN       uint32   `json:"lun"`
}

// Store keeps one file per volume in a directory.
type Store struct {
	dir string
}

// NewStore returns a Store in dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// Save writes info atomically, so that a crash never leaves a truncated file.
func (s *Store) Save(info Info) error {
	info.Version = currentVersion

	data, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("encode stage information: %w", err)
	}

	err = os.MkdirAll(s.dir, dirPerm)
	if err != nil {
		return fmt.Errorf("create stage directory: %w", err)
	}

	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create stage file: %w", err)
	}

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}

	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Chmod(tmp.Name(), filePerm)
	}

	if err == nil {
		err = os.Rename(tmp.Name(), s.path(info.VolumeID))
	}

	if err != nil {
		return errors.Join(fmt.Errorf("write stage file: %w", err), os.Remove(tmp.Name()))
	}

	return nil
}

// Load returns the information of volumeID, or [ErrNotFound].
func (s *Store) Load(volumeID string) (Info, error) {
	data, err := os.ReadFile(s.path(volumeID))
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, fmt.Errorf("%w: %s", ErrNotFound, volumeID)
	}

	if err != nil {
		return Info{}, fmt.Errorf("read stage file: %w", err)
	}

	var info Info

	err = json.Unmarshal(data, &info)
	if err != nil {
		return Info{}, fmt.Errorf("decode stage file: %w", err)
	}

	return info, nil
}

// Delete removes the information of volumeID. Missing information is not an error.
func (s *Store) Delete(volumeID string) error {
	err := os.Remove(s.path(volumeID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete stage file: %w", err)
	}

	return nil
}

// path hashes the volume ID because it may contain characters that are not safe in file names.
func (s *Store) path(volumeID string) string {
	sum := sha256.Sum256([]byte(volumeID))

	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".json")
}
