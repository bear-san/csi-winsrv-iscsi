// Package chap validates the CHAP credentials shared by the controller, the node plugin, and the agent.
package chap

import (
	"errors"
	"fmt"
	"log/slog"
)

// Keys of the CSI secrets, the same as the Kubernetes in-tree iSCSI volume and csi-driver-iscsi
// so that existing Secrets can be reused.
const (
	KeyUsername   = "node.session.auth.username"
	KeyPassword   = "node.session.auth.password" //nolint:gosec // A Secret key name, not a credential.
	KeyUsernameIn = "node.session.auth.username_in"
	KeyPasswordIn = "node.session.auth.password_in" //nolint:gosec // A Secret key name, not a credential.
)

// Length limits. The secret limits follow the Microsoft iSCSI initiator and are assumed to apply to the
// iSCSI Target Server as well (design doc V9); the name limit is the iSCSI name limit.
const (
	MaxUsernameLen = 223
	MinSecretLen   = 12
	MaxSecretLen   = 16

	firstPrintable = 0x21
	lastPrintable  = 0x7e
)

// ErrInvalid is returned for malformed CHAP credentials.
var ErrInvalid = errors.New("invalid CHAP credentials")

// Credential is a CHAP name and secret.
type Credential struct {
	Username string
	Secret   string
}

// IsZero reports whether the credential is unset.
func (c Credential) IsZero() bool {
	return c.Username == "" && c.Secret == ""
}

// String keeps the secret out of formatted output.
func (c Credential) String() string {
	return fmt.Sprintf("{Username:%s Secret:[REDACTED]}", c.Username)
}

// GoString keeps the secret out of %#v output.
func (c Credential) GoString() string {
	return c.String()
}

// LogValue keeps the secret out of logs.
func (c Credential) LogValue() slog.Value {
	return slog.GroupValue(slog.String("username", c.Username))
}

// Validate checks the name and the secret.
func (c Credential) Validate() error {
	if len(c.Username) == 0 || len(c.Username) > MaxUsernameLen || !printable(c.Username) {
		return fmt.Errorf("%w: the user name must be 1 to %d printable ASCII characters without spaces",
			ErrInvalid, MaxUsernameLen)
	}

	if len(c.Secret) < MinSecretLen || len(c.Secret) > MaxSecretLen || !printable(c.Secret) {
		return fmt.Errorf("%w: the secret must be %d to %d printable ASCII characters without spaces",
			ErrInvalid, MinSecretLen, MaxSecretLen)
	}

	return nil
}

// Auth is the CHAP configuration of a volume. The zero value disables CHAP.
type Auth struct {
	// Initiator authenticates the initiator to the target.
	Initiator Credential
	// Target authenticates the target to the initiator (mutual CHAP). It requires Initiator.
	Target Credential
}

// Enabled reports whether the target requires CHAP.
func (a Auth) Enabled() bool {
	return !a.Initiator.IsZero()
}

// Mutual reports whether the target authenticates itself too.
func (a Auth) Mutual() bool {
	return !a.Target.IsZero()
}

// Validate checks both credentials and how they combine.
func (a Auth) Validate() error {
	if !a.Enabled() {
		if a.Mutual() {
			return fmt.Errorf("%w: mutual CHAP requires the initiator credentials", ErrInvalid)
		}

		return nil
	}

	err := a.Initiator.Validate()
	if err != nil {
		return fmt.Errorf("initiator: %w", err)
	}

	if !a.Mutual() {
		return nil
	}

	err = a.Target.Validate()
	if err != nil {
		return fmt.Errorf("target: %w", err)
	}

	// RFC 7143 section 12.1.3 forbids one secret for both directions.
	if a.Target.Secret == a.Initiator.Secret {
		return fmt.Errorf("%w: mutual CHAP must use a different secret in each direction", ErrInvalid)
	}

	return nil
}

// FromSecrets reads and validates the CHAP keys of CSI secrets. Other keys are ignored so that a Secret
// can be shared with other uses. No CHAP keys means CHAP is disabled.
func FromSecrets(secrets map[string]string) (Auth, error) {
	a := Auth{
		Initiator: Credential{Username: secrets[KeyUsername], Secret: secrets[KeyPassword]},
		Target:    Credential{Username: secrets[KeyUsernameIn], Secret: secrets[KeyPasswordIn]},
	}

	err := a.Validate()
	if err != nil {
		return Auth{}, err
	}

	return a, nil
}

func printable(s string) bool {
	for i := range len(s) {
		if s[i] < firstPrintable || s[i] > lastPrintable {
			return false
		}
	}

	return true
}
