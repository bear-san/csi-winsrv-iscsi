//go:build !windows

package winsvc

// IsService reports whether the process was started by the Service Control Manager.
func IsService() (bool, error) {
	return false, nil
}

// Run returns ErrUnsupported.
func Run(string, RunFunc) error {
	return ErrUnsupported
}

// Install returns ErrUnsupported.
func Install(InstallOptions) error {
	return ErrUnsupported
}

// Uninstall returns ErrUnsupported.
func Uninstall(string) error {
	return ErrUnsupported
}
