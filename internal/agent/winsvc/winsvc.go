// Package winsvc runs the agent as a Windows service and installs it.
package winsvc

import (
	"context"
	"errors"
)

// ErrUnsupported is returned on operating systems other than Windows.
var ErrUnsupported = errors.New("windows services are not supported on this operating system")

// RunFunc runs until ctx is canceled and returns nil on a clean shutdown.
type RunFunc func(ctx context.Context) error

// InstallOptions describe the service to register.
type InstallOptions struct {
	Name        string
	DisplayName string
	Description string
	ExePath     string
	Args        []string
}
