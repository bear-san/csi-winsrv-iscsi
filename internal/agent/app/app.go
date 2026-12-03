// Package app wires the agent together and implements its command line.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/agentmetrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/config"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/server"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/winsvc"
	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mtls"
)

// ServiceName is the Windows service name.
const ServiceName = "csi-winsrv-iscsi-agent"

const (
	defaultConfigPath = `C:\ProgramData\csi-winsrv-iscsi\agent.yaml`
	// shutdownTimeout bounds how long in-flight requests and detached operations may delay a stop.
	shutdownTimeout = 30 * time.Second

	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

var errUsage = errors.New("usage error")

// Main runs the command line with args (excluding the program name) and returns the exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, stdout, stderr)

	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errUsage), errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintln(stderr, err)
		_, _ = fmt.Fprintln(stderr, "usage: csi-winsrv-iscsi-agent run|install|uninstall|version [--config PATH]")

		return exitUsage
	default:
		_, _ = fmt.Fprintln(stderr, "error:", err)

		return exitError
	}
}

// Version returns the module version embedded by the Go toolchain.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "(devel)"
	}

	return info.Main.Version
}

// Options are the dependencies of [ServeListener].
type Options struct {
	Config   *config.Config
	Logger   *slog.Logger
	Client   targetserver.Client
	Listener net.Listener
	// PrepareDirectories creates pool directories, which only makes sense on the Windows host itself.
	PrepareDirectories bool
	// Registry records gRPC metrics when set. With MetricsListener, it is served there, and Metrics,
	// when set, is refreshed periodically.
	Registry        *prometheus.Registry
	Metrics         *agentmetrics.Metrics
	MetricsListener net.Listener
}

// ServeListener serves the agent API on opts.Listener until ctx is canceled.
func ServeListener(ctx context.Context, opts Options) error {
	cfg := opts.Config

	err := opts.Client.CheckPrerequisites(ctx)
	if err != nil {
		return fmt.Errorf("check prerequisites: %w", err)
	}

	portals, err := resolvePortals(ctx, cfg.ISCSI.Portals, opts.Client)
	if err != nil {
		return err
	}

	pools, err := preparePools(cfg.Pools, opts.PrepareDirectories)
	if err != nil {
		return err
	}

	manager, err := volume.NewManager(opts.Client, volume.Config{
		Pools:            pools,
		Portals:          portals,
		MaxCapacityBytes: cfg.Limits.MaxVolumeSizeBytes,
	})
	if err != nil {
		return fmt.Errorf("configure volumes: %w", err)
	}

	tlsCfg, err := mtls.NewServerConfig(mtls.ServerFiles{
		CertFile:     cfg.TLS.CertFile,
		KeyFile:      cfg.TLS.KeyFile,
		ClientCAFile: cfg.TLS.ClientCAFile,
	}, cfg.TLS.AllowedClientNames, opts.Logger)
	if err != nil {
		return fmt.Errorf("configure TLS: %w", err)
	}

	srv := server.New(manager, opts.Logger, server.Config{
		Version:                 Version(),
		MaxConcurrentOperations: cfg.Limits.MaxConcurrentOperations,
		OperationTimeout:        cfg.Limits.OperationTimeout,
	})
	g := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)), grpc.ChainUnaryInterceptor(interceptors(opts)...))
	agentv1.RegisterAgentServiceServer(g, srv)

	// If any of the servers fails, the others are stopped too.
	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error { return serve(egCtx, opts, g, srv, portals) })

	if opts.MetricsListener != nil && opts.Registry != nil {
		eg.Go(func() error { return metrics.Serve(egCtx, opts.MetricsListener, opts.Registry) })

		if opts.Metrics != nil {
			eg.Go(func() error {
				return opts.Metrics.Run(egCtx, manager, cfg.Metrics.RefreshInterval, opts.Logger)
			})
		}
	}

	err = eg.Wait()
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

func interceptors(opts Options) []grpc.UnaryServerInterceptor {
	var list []grpc.UnaryServerInterceptor

	if opts.Registry != nil {
		// Outermost, so that requests rejected or recovered by the other interceptor are counted too.
		list = append(list, metrics.NewGRPC(opts.Registry, "agent").UnaryInterceptor())
	}

	return append(list, server.UnaryInterceptor(opts.Logger))
}

func serve(ctx context.Context, opts Options, g *grpc.Server, srv *server.Server, portals []string) error {
	served := make(chan error, 1)

	go func() { served <- g.Serve(opts.Listener) }()

	opts.Logger.InfoContext(ctx, "agent started",
		slog.String("address", opts.Listener.Addr().String()),
		slog.String("version", Version()),
		slog.Any("portals", portals))

	var serveErr error

	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}

	// The shutdown deadline must not inherit ctx, which is already canceled at this point.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	stopped := make(chan struct{})

	go func() {
		g.GracefulStop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-stopCtx.Done():
		g.Stop()
		<-stopped
	}

	if serveErr == nil {
		serveErr = <-served
	}

	drainErr := srv.Drain(stopCtx)
	opts.Logger.InfoContext(ctx, "agent stopped")

	return errors.Join(serveErr, drainErr)
}

func resolvePortals(ctx context.Context, configured []string, client targetserver.Client) ([]string, error) {
	if len(configured) > 0 {
		return configured, nil
	}

	detected, err := client.GetPortals(ctx)
	if err != nil {
		return nil, fmt.Errorf("detect portals: %w", err)
	}

	var portals []string

	for _, p := range detected {
		ip := net.ParseIP(p.Address)
		// These addresses are meaningless to an initiator on another host.
		if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}

		portals = append(portals, net.JoinHostPort(ip.String(), strconv.Itoa(p.Port)))
	}

	if len(portals) == 0 {
		return nil, errors.New("no usable iSCSI portal was detected; set iscsi.portals in the configuration")
	}

	return portals, nil
}

func preparePools(pools []config.Pool, create bool) ([]volume.Pool, error) {
	out := make([]volume.Pool, 0, len(pools))

	for _, p := range pools {
		if create {
			err := os.MkdirAll(p.Path, 0o750)
			if err != nil {
				return nil, fmt.Errorf("create pool directory: %w", err)
			}
		}

		out = append(out, volume.Pool{Name: p.Name, Path: p.Path})
	}

	return out, nil
}

func dispatch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: missing command", errUsage)
	}

	switch args[0] {
	case "run":
		return runCommand(ctx, args[1:], stderr)
	case "install":
		return installCommand(args[1:], stderr)
	case "uninstall":
		return uninstallCommand(args[1:], stderr)
	case "version":
		_, err := fmt.Fprintln(stdout, Version())

		return err
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

func parseConfigFlag(name string, args []string, stderr io.Writer) (string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path to the agent configuration file")

	err := fs.Parse(args)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errUsage, err)
	}

	if fs.NArg() > 0 {
		return "", fmt.Errorf("%w: unexpected arguments %v", errUsage, fs.Args())
	}

	return *path, nil
}

func runCommand(ctx context.Context, args []string, stderr io.Writer) error {
	path, err := parseConfigFlag("run", args, stderr)
	if err != nil {
		return err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return err
	}

	logger, closeLog, err := newLogger(cfg.Log, stderr)
	if err != nil {
		return err
	}

	defer func() { _ = closeLog() }()

	run := func(ctx context.Context) error { return serveConfig(ctx, cfg, logger) }

	isService, err := winsvc.IsService()
	if err != nil {
		return err
	}

	if isService {
		return winsvc.Run(ServiceName, run)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	return run(ctx)
}

func serveConfig(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	opts := Options{
		Config:             cfg,
		Logger:             logger,
		PrepareDirectories: cfg.Backend == config.BackendPowerShell,
	}

	var (
		lc        net.ListenConfig
		psOptions []powershell.Option
	)

	if cfg.Metrics.Listen != "" {
		opts.Registry = metrics.NewRegistry()
		opts.Metrics = agentmetrics.New(opts.Registry)
		psOptions = append(psOptions, powershell.WithObserver(opts.Metrics.ObservePowerShell))
	}

	client, err := newClient(cfg, logger, psOptions...)
	if err != nil {
		return err
	}

	opts.Client = client

	opts.Listener, err = lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	if cfg.Metrics.Listen != "" {
		opts.MetricsListener, err = lc.Listen(ctx, "tcp", cfg.Metrics.Listen)
		if err != nil {
			return errors.Join(fmt.Errorf("listen for metrics: %w", err), opts.Listener.Close())
		}
	}

	return ServeListener(ctx, opts)
}

func newClient(cfg *config.Config, logger *slog.Logger, opts ...powershell.Option) (targetserver.Client, error) {
	if cfg.Backend == config.BackendFake {
		logger.Warn("using the in-memory fake backend; nothing is provisioned on the iSCSI Target Server")

		return fake.New(), nil
	}

	client, err := powershell.New(powershell.ExecRunner{}, logger, opts...)
	if err != nil {
		return nil, fmt.Errorf("create PowerShell client: %w", err)
	}

	return client, nil
}

func newLogger(cfg config.Log, stderr io.Writer) (*slog.Logger, func() error, error) {
	var level slog.Level

	err := level.UnmarshalText([]byte(cfg.Level))
	if err != nil {
		return nil, nil, fmt.Errorf("log level: %w", err)
	}

	out, closeFn := stderr, func() error { return nil }

	if cfg.File != "" {
		f, openErr := os.OpenFile(cfg.File, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if openErr != nil {
			return nil, nil, fmt.Errorf("open log file: %w", openErr)
		}

		out, closeFn = f, f.Close
	}

	return slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level})), closeFn, nil
}

func installCommand(args []string, stderr io.Writer) error {
	path, err := parseConfigFlag("install", args, stderr)
	if err != nil {
		return err
	}

	// Validating now avoids installing a service that fails at every start.
	_, err = config.Load(path)
	if err != nil {
		return err
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	return winsvc.Install(winsvc.InstallOptions{
		Name:        ServiceName,
		DisplayName: "csi-winsrv-iscsi agent",
		Description: "Provisions iSCSI targets for the csi-winsrv-iscsi CSI driver.",
		ExePath:     exe,
		Args:        []string{"run", "--config", absPath},
	})
}

func uninstallCommand(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)

	err := fs.Parse(args)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	return winsvc.Uninstall(ServiceName)
}
