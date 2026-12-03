//go:build !linux

package mounter

import (
	"errors"
	"fmt"
)

// FilesystemStats returns the usage of the file system mounted at path. Only Linux nodes are supported.
func (m *Mounter) FilesystemStats(path string) (Stats, error) {
	return Stats{}, fmt.Errorf("statfs %s: %w", path, errors.ErrUnsupported)
}
