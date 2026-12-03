package agentclient

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/bear-san/csi-winsrv-iscsi/internal/volumeid"
)

// ErrInvalidConfig is returned for a configuration that cannot be used.
var ErrInvalidConfig = errors.New("invalid controller configuration")

// Config is the controller configuration file.
type Config struct {
	Backends []Backend `yaml:"backends"`
}

// Backend is an agent on a Windows Server.
type Backend struct {
	// Name is the backend name referenced by StorageClass parameters and embedded in volume IDs.
	Name string `yaml:"name"`
	// Endpoint is the "host:port" address of the agent.
	Endpoint string `yaml:"endpoint"`
	// ServerName is the name expected in the agent certificate. Defaults to the host of Endpoint.
	ServerName string `yaml:"serverName"`
	TLS        TLS    `yaml:"tls"`
	// Portals override the portals reported by the agent when set.
	Portals []string `yaml:"portals"`
}

// TLS are the PEM files used to authenticate to an agent.
type TLS struct {
	CAFile   string `yaml:"caFile"`
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
}

// Load reads and validates the configuration file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read controller configuration: %w", err)
	}

	return Parse(data)
}

// Parse decodes and validates a configuration.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// Rejecting unknown keys keeps a misspelled key from silently falling back to a default.
	dec.KnownFields(true)

	var cfg Config

	err := dec.Decode(&cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}

	err = cfg.validate()
	if err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (c *Config) validate() error {
	if len(c.Backends) == 0 {
		return fmt.Errorf("%w: at least one backend is required", ErrInvalidConfig)
	}

	seen := make(map[string]bool, len(c.Backends))

	for i := range c.Backends {
		b := &c.Backends[i]

		err := b.validate()
		if err != nil {
			return fmt.Errorf("%w: backend %q: %w", ErrInvalidConfig, b.Name, err)
		}

		if seen[b.Name] {
			return fmt.Errorf("%w: duplicate backend %q", ErrInvalidConfig, b.Name)
		}

		seen[b.Name] = true
	}

	return nil
}

func (b *Backend) validate() error {
	if !volumeid.ValidLabel(b.Name) {
		return errors.New("name must be 1 to 20 lowercase letters, digits, or hyphens")
	}

	host, err := validHostPort(b.Endpoint)
	if err != nil {
		return fmt.Errorf("endpoint: %w", err)
	}

	if b.ServerName == "" {
		b.ServerName = host
	}

	if b.TLS.CAFile == "" || b.TLS.CertFile == "" || b.TLS.KeyFile == "" {
		return errors.New("tls.caFile, tls.certFile, and tls.keyFile are required")
	}

	for _, p := range b.Portals {
		// Nodes find the device under /dev/disk/by-path, whose names contain IP addresses only.
		h, portalErr := validHostPort(p)
		if portalErr != nil || net.ParseIP(h) == nil {
			return fmt.Errorf("portal %q must be an IP address and a port", p)
		}
	}

	return nil
}

func validHostPort(s string) (string, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return "", fmt.Errorf("%q: %w", s, err)
	}

	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || host == "" {
		return "", fmt.Errorf("%q must be host:port", s)
	}

	return host, nil
}
