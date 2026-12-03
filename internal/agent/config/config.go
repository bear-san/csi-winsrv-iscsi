// Package config loads the agent configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"
)

// Backend names.
const (
	BackendPowerShell = "powershell"
	// BackendFake keeps state in memory; it exists for development and tests.
	BackendFake = "fake"
)

const (
	defaultListen                  = "0.0.0.0:9443"
	defaultMaxVolumeSizeBytes      = 1 << 40
	defaultMaxConcurrentOperations = 4
	// defaultOperationTimeout leaves room for zero-filling a large fixed VHDX.
	defaultOperationTimeout = 30 * time.Minute
	defaultLogLevel         = "info"
	// defaultRefreshInterval keeps the PowerShell load of the inventory metrics low.
	defaultRefreshInterval = time.Minute
)

// ErrInvalid is returned for configuration that cannot be used.
var ErrInvalid = errors.New("invalid configuration")

// Config is the agent configuration.
type Config struct {
	Listen  string  `yaml:"listen"`
	Backend string  `yaml:"backend"`
	TLS     TLS     `yaml:"tls"`
	ISCSI   ISCSI   `yaml:"iscsi"`
	Pools   []Pool  `yaml:"pools"`
	Limits  Limits  `yaml:"limits"`
	Log     Log     `yaml:"log"`
	Metrics Metrics `yaml:"metrics"`
}

// Metrics configures the Prometheus endpoint.
type Metrics struct {
	// Listen is the "host:port" to serve plain HTTP metrics on. Metrics are disabled when empty.
	Listen string `yaml:"listen"`
	// RefreshInterval is how often the volume and pool metrics are read from the target server.
	RefreshInterval time.Duration `yaml:"refreshInterval"`
}

// TLS configures mutual TLS. Plaintext is deliberately not supported.
type TLS struct {
	CertFile     string `yaml:"certFile"`
	KeyFile      string `yaml:"keyFile"`
	ClientCAFile string `yaml:"clientCAFile"`
	// AllowedClientNames are DNS or URI SANs a client certificate must carry one of.
	AllowedClientNames []string `yaml:"allowedClientNames"`
}

// ISCSI configures what initiators are told.
type ISCSI struct {
	// Portals are "host:port" addresses. When empty, the enabled portals of the target server are used.
	Portals []string `yaml:"portals"`
}

// Pool is a directory dedicated to VHDX files created by the agent.
type Pool struct {
	Name string `yaml:"name"`
	Path string `yaml:"path"`
}

// Limits bounds what callers can request.
type Limits struct {
	MaxVolumeSizeBytes      int64         `yaml:"maxVolumeSizeBytes"`
	MaxConcurrentOperations int           `yaml:"maxConcurrentOperations"`
	OperationTimeout        time.Duration `yaml:"operationTimeout"`
}

// Log configures logging.
type Log struct {
	// File is appended to. Logs go to stderr when empty, which is lost when running as a service.
	File  string `yaml:"file"`
	Level string `yaml:"level"`
}

// Load reads and validates the file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	return Parse(data)
}

// Parse decodes and validates YAML, applying defaults.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// Unknown keys are rejected so that a typo does not silently fall back to a default.
	dec.KnownFields(true)

	var cfg Config

	err := dec.Decode(&cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	cfg.applyDefaults()

	err = cfg.validate()
	if err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = defaultListen
	}

	if c.Backend == "" {
		c.Backend = BackendPowerShell
	}

	if c.Limits.MaxVolumeSizeBytes == 0 {
		c.Limits.MaxVolumeSizeBytes = defaultMaxVolumeSizeBytes
	}

	if c.Limits.MaxConcurrentOperations == 0 {
		c.Limits.MaxConcurrentOperations = defaultMaxConcurrentOperations
	}

	if c.Limits.OperationTimeout == 0 {
		c.Limits.OperationTimeout = defaultOperationTimeout
	}

	if c.Log.Level == "" {
		c.Log.Level = defaultLogLevel
	}

	if c.Metrics.RefreshInterval == 0 {
		c.Metrics.RefreshInterval = defaultRefreshInterval
	}
}

func (c *Config) validate() error {
	var errs []error

	if c.Backend != BackendPowerShell && c.Backend != BackendFake {
		errs = append(errs, fmt.Errorf("backend must be %q or %q", BackendPowerShell, BackendFake))
	}

	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen: %w", err))
	}

	if c.TLS.CertFile == "" || c.TLS.KeyFile == "" || c.TLS.ClientCAFile == "" {
		errs = append(errs, errors.New("tls.certFile, tls.keyFile, and tls.clientCAFile are required"))
	}

	if len(c.TLS.AllowedClientNames) == 0 {
		errs = append(errs, errors.New("tls.allowedClientNames must not be empty"))
	}

	if c.Backend == BackendFake && len(c.ISCSI.Portals) == 0 {
		errs = append(errs, errors.New("iscsi.portals is required with the fake backend"))
	}

	for _, p := range c.ISCSI.Portals {
		if err := validatePortal(p); err != nil {
			errs = append(errs, err)
		}
	}

	if len(c.Pools) == 0 {
		errs = append(errs, errors.New("at least one pool is required"))
	}

	if c.Limits.MaxVolumeSizeBytes < 0 || c.Limits.MaxConcurrentOperations < 0 || c.Limits.OperationTimeout < 0 {
		errs = append(errs, errors.New("limits must not be negative"))
	}

	if c.Metrics.Listen != "" {
		if _, _, err := net.SplitHostPort(c.Metrics.Listen); err != nil {
			errs = append(errs, fmt.Errorf("metrics.listen: %w", err))
		}
	}

	if c.Metrics.RefreshInterval < 0 {
		errs = append(errs, errors.New("metrics.refreshInterval must not be negative"))
	}

	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

func validatePortal(portal string) error {
	host, port, err := net.SplitHostPort(portal)
	if err != nil {
		return fmt.Errorf("portal %q: %w", portal, err)
	}

	n, err := strconv.ParseUint(port, 10, 16)
	if host == "" || err != nil || n == 0 {
		return fmt.Errorf("portal %q must be host:port", portal)
	}

	return nil
}
