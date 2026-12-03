package volume

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
)

const (
	mib = 1 << 20
	// minCapacityBytes stays above the 3 MB VHDX minimum regardless of whether MB means 10^6 or 2^20.
	minCapacityBytes = 4 * mib
	maxCSINameBytes  = 128
	// maxIQNBytes is the iSCSI name length limit from RFC 3720.
	maxIQNBytes = 223
	maxNameLen  = 63

	descriptionPrefix = "csi-winsrv-iscsi/v1 name="
)

// nameRE also bounds the length so that names fit in target names and file names.
var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var poolNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$`)

var iqnRE = regexp.MustCompile(
	`^(?i)(iqn\.[0-9]{4}-[0-9]{2}\.[a-z0-9][a-z0-9.-]*(:[!-~]+)?|eui\.[0-9a-f]{16}|naa\.[0-9a-f]{16}([0-9a-f]{16})?)$`,
)

var windowsDirRE = regexp.MustCompile(`^[A-Za-z]:\\`)

func validateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%w: name %q must match %s", ErrInvalidArgument, name, nameRE)
	}

	return nil
}

func validatePoolName(name string) error {
	if !poolNameRE.MatchString(name) {
		return fmt.Errorf("%w: pool name %q must match %s", ErrInvalidArgument, name, poolNameRE)
	}

	return nil
}

// validateCSIName keeps the name safe to embed in a single-line description.
func validateCSIName(name string) error {
	if name == "" || len(name) > maxCSINameBytes {
		return fmt.Errorf("%w: csi name must be 1 to %d bytes", ErrInvalidArgument, maxCSINameBytes)
	}

	if strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%w: csi name must not contain control characters", ErrInvalidArgument)
	}

	return nil
}

func validateIQN(iqn string) error {
	if len(iqn) > maxIQNBytes || !iqnRE.MatchString(iqn) {
		return fmt.Errorf("%w: %q is not a valid iSCSI initiator name", ErrInvalidArgument, iqn)
	}

	return nil
}

// validatePoolPath accepts only absolute local paths because New-IscsiVirtualDisk rejects network paths.
func validatePoolPath(path string) error {
	if !windowsDirRE.MatchString(path) {
		return fmt.Errorf("%w: pool path %q must be an absolute path such as D:\\csi", ErrInvalidArgument, path)
	}

	rest := strings.TrimSuffix(path[len(`C:\`):], `\`)
	if rest == "" {
		return nil
	}

	for seg := range strings.SplitSeq(rest, `\`) {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `<>:"/|?*`) {
			return fmt.Errorf("%w: pool path %q has an invalid component %q", ErrInvalidArgument, path, seg)
		}
	}

	return nil
}

// capacityBytes rounds up to MiB because VHDX sizes must be sector aligned and MiB keeps them aligned for any sector size.
func capacityBytes(requested, maxBytes int64) (uint64, error) {
	if requested < 0 {
		return 0, fmt.Errorf("%w: capacity must not be negative", ErrInvalidArgument)
	}

	if requested > math.MaxInt64-mib {
		return 0, fmt.Errorf("%w: capacity %d exceeds the maximum %d", ErrOutOfRange, requested, maxBytes)
	}

	size := max((requested+mib-1)/mib*mib, minCapacityBytes)
	if size > maxBytes {
		return 0, fmt.Errorf("%w: capacity %d exceeds the maximum %d", ErrOutOfRange, size, maxBytes)
	}

	return uint64(size), nil
}

func formatDescription(csiName string) string {
	return descriptionPrefix + csiName
}

func parseDescription(description string) (string, bool) {
	csiName, ok := strings.CutPrefix(description, descriptionPrefix)
	if !ok || csiName == "" {
		return "", false
	}

	return csiName, true
}

func diskPath(poolPath, name string) string {
	return strings.TrimSuffix(poolPath, `\`) + `\` + name + ".vhdx"
}
