// Package volumeid builds and parses CSI volume IDs and derives Windows-side volume names.
//
// A volume ID is "<backend>/<pool>/<name>". Volume IDs are stored in PersistentVolumes,
// so the format must stay readable by every later version.
package volumeid

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalid is returned for a string that is not a volume ID of this driver.
var ErrInvalid = errors.New("invalid volume ID")

const (
	separator = "/"
	parts     = 3
	// hashedPrefix lets an administrator tell hashed names from verbatim ones on the Windows Server.
	hashedPrefix = "csi-"
	hashedDigits = 32
)

var (
	// nameRE matches names usable as both a target name and a file name on the agent.
	nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// labelRE matches backend and pool names.
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$`)
)

// ID identifies a volume.
type ID struct {
	Backend string
	Pool    string
	Name    string
}

// String returns the volume ID.
func (id ID) String() string {
	return id.Backend + separator + id.Pool + separator + id.Name
}

// Parse parses a volume ID.
func Parse(s string) (ID, error) {
	p := strings.Split(s, separator)
	if len(p) != parts {
		return ID{}, fmt.Errorf("%w: %q", ErrInvalid, s)
	}

	id := ID{Backend: p[0], Pool: p[1], Name: p[2]}

	err := id.Validate()
	if err != nil {
		return ID{}, err
	}

	return id, nil
}

// Validate reports whether every part of the ID is well-formed.
func (id ID) Validate() error {
	if !ValidLabel(id.Backend) || !ValidLabel(id.Pool) || !nameRE.MatchString(id.Name) {
		return fmt.Errorf("%w: %q", ErrInvalid, id.String())
	}

	return nil
}

// ValidLabel reports whether s is usable as a backend or pool name.
func ValidLabel(s string) bool {
	return labelRE.MatchString(s)
}

// NameFor derives the Windows-side volume name from a CreateVolumeRequest name.
// The result depends only on csiName, which keeps CreateVolume idempotent.
func NameFor(csiName string) string {
	if nameRE.MatchString(csiName) {
		return csiName
	}

	sum := sha256.Sum256([]byte(csiName))

	return hashedPrefix + hex.EncodeToString(sum[:])[:hashedDigits]
}
