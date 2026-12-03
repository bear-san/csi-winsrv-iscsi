// Package iqn validates iSCSI names.
package iqn

import (
	"errors"
	"fmt"
	"regexp"
)

// MaxBytes is the iSCSI name length limit from RFC 3720.
const MaxBytes = 223

// ErrInvalid is returned for a string that is not an iSCSI name.
var ErrInvalid = errors.New("invalid iSCSI name")

var nameRE = regexp.MustCompile(
	`^(?i)(iqn\.[0-9]{4}-[0-9]{2}\.[a-z0-9][a-z0-9.-]*(:[!-~]+)?|eui\.[0-9a-f]{16}|naa\.[0-9a-f]{16}([0-9a-f]{16})?)$`,
)

// Validate returns [ErrInvalid] unless s is an iqn., eui., or naa. name.
func Validate(s string) error {
	if len(s) > MaxBytes || !nameRE.MatchString(s) {
		return fmt.Errorf("%w: %q", ErrInvalid, s)
	}

	return nil
}
