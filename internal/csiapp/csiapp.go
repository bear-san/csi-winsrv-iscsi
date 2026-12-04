// Package csiapp wires the controller and node plugin together and implements their command line.
package csiapp

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iqn"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi"
	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/mounter"
	"github.com/bear-san/csi-winsrv-iscsi/internal/orphans"
	"github.com/bear-san/csi-winsrv-iscsi/internal/stage"
)

const (
	// DefaultDriverName is the name registered in the CSIDriver object.
	DefaultDriverName = "winsrv-iscsi.csi.in-forest.cloud"

	defaultEndpoint   = "unix:///csi/csi.sock"
	defaultConfigPath = "/etc/csi-winsrv-iscsi/controller.yaml"
	defaultHostRoot   = "/host"
	// shutdownTimeout stays below the default 30 second termination grace period of a Pod.
	shutdownTimeout = 20 * time.Second
	orphansTimeout  = 5 * time.Minute
	// maxNodeIDBytes is the limit the CSI spec recommends for compatibility with older COs.
	maxNodeIDBytes = 128
	maxDriverName  = 63

	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

var (
	errUsage = errors.New("usage error")
	// driverNameRE is the domain-name notation the CSI spec requires for driver names.
	driverNameRE = regexp.MustCompile(`^[a-zA-Z0-9]([-a-zA-Z0-9.]*[a-zA-Z0-9])?$`)
)

// Main runs the command line with args (excluding the program name) and returns the exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, stdout, stderr)

	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errUsage), errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintln(stderr, err)
		_, _ = fmt.Fprintln(stderr, "usage: csi-winsrv-iscsi controller|node|orphans|version [flags]")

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

type commonFlags struct {
	endpoint       string
	driverName     string
	logLevel       string
	metricsAddress string
}

func (c *commonFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.endpoint, "endpoint", defaultEndpoint, "CSI endpoint (unix:///path)")
	fs.StringVar(&c.driverName, "driver-name", DefaultDriverName, "CSI driver name")
	fs.StringVar(&c.logLevel, "log-level", "info", "log level (debug, info, warn, error)")
	fs.StringVar(&c.metricsAddress, "metrics-address", "",
		"address to serve Prometheus metrics on, such as :9810 (disabled when empty)")
}

// withMetrics opens the metrics listener of common, if any, and adds it to opts.
func withMetrics(ctx context.Context, common commonFlags, opts ServeOptions) (ServeOptions, error) {
	if common.metricsAddress == "" {
		return opts, nil
	}

	var lc net.ListenConfig

	lis, err := lc.Listen(ctx, "tcp", common.metricsAddress)
	if err != nil {
		return opts, fmt.Errorf("listen for metrics: %w", err)
	}

	opts.MetricsListener = lis
	opts.Registry = metrics.NewRegistry()

	return opts, nil
}

func dispatch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: missing command", errUsage)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "controller":
		return controllerCommand(ctx, args[1:], stdout, stderr)
	case "node":
		return nodeCommand(ctx, args[1:], stdout, stderr)
	case "orphans":
		return orphansCommand(ctx, args[1:], stdout, stderr)
	case "version":
		_, err := fmt.Fprintln(stdout, Version())

		return err
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("%w: unexpected arguments %v", errUsage, fs.Args())
	}

	return nil
}

func controllerCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("controller", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var common commonFlags

	common.register(fs)
	configPath := fs.String("config", defaultConfigPath, "path to the controller configuration file")

	err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	logger, err := newLogger(common, stdout)
	if err != nil {
		return err
	}

	cfg, err := agentclient.Load(*configPath)
	if err != nil {
		return err
	}

	agents, err := agentclient.Dial(cfg, logger)
	if err != nil {
		return err
	}

	defer func() { _ = agents.Close() }()

	opts, err := withMetrics(ctx, common, ServeOptions{
		Endpoint:   common.endpoint,
		Logger:     logger,
		Identity:   driver.NewIdentity(common.driverName, Version(), true),
		Controller: driver.NewController(agents),
	})
	if err != nil {
		return err
	}

	return Serve(ctx, opts)
}

func nodeCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("node", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var common commonFlags

	common.register(fs)
	hostRoot := fs.String("host-root", defaultHostRoot, "host root directory mounted into the container")
	stateDir := fs.String("state-dir", "", "directory for stage information "+
		"(default /var/lib/kubelet/plugins/<driver-name>/volumes)")

	err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	logger, err := newLogger(common, stdout)
	if err != nil {
		return err
	}

	nodeID, err := readNodeID(filepath.Join(*hostRoot, "etc", "iscsi", "initiatorname.iscsi"))
	if err != nil {
		return err
	}

	if *stateDir == "" {
		*stateDir = filepath.Join("/var/lib/kubelet/plugins", common.driverName, "volumes")
	}

	node := driver.NewNode(
		driver.NodeConfig{NodeID: nodeID},
		iscsi.New(iscsi.ExecRunner{HostRoot: *hostRoot}),
		mounter.New(),
		stage.NewStore(*stateDir),
	)

	opts, err := withMetrics(ctx, common, ServeOptions{
		Endpoint: common.endpoint,
		Logger:   logger.With(slog.String("nodeID", nodeID)),
		Identity: driver.NewIdentity(common.driverName, Version(), false),
		Node:     node,
	})
	if err != nil {
		return err
	}

	return Serve(ctx, opts)
}

// orphansCommand reports volumes without PersistentVolumes. It only reads, so that an administrator
// decides what to delete.
func orphansCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("orphans", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", defaultConfigPath, "path to the controller configuration file")
	driverName := fs.String("driver-name", DefaultDriverName, "CSI driver name in the PersistentVolumes")
	pvList := fs.String("pv-list", "-", `output of "kubectl get pv -o json", or - for standard input`)
	timeout := fs.Duration("timeout", orphansTimeout, "time limit for listing the volumes of all backends")

	err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	pvs, err := readPersistentVolumes(*pvList)
	if err != nil {
		return err
	}

	cfg, err := agentclient.Load(*configPath)
	if err != nil {
		return err
	}

	agents, err := agentclient.Dial(cfg, slog.New(slog.NewTextHandler(stderr, nil)))
	if err != nil {
		return err
	}

	defer func() { _ = agents.Close() }()

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	report, err := orphans.Find(ctx, agents, pvs, *driverName)
	if err != nil {
		return err
	}

	return orphans.Write(stdout, report)
}

func readPersistentVolumes(path string) ([]orphans.PersistentVolume, error) {
	if path == "-" {
		return orphans.ParsePersistentVolumes(os.Stdin)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open PersistentVolume list: %w", err)
	}

	defer func() { _ = f.Close() }()

	return orphans.ParsePersistentVolumes(f)
}

// readNodeID reads the initiator name used as the node ID; the controller passes it to the agent as is.
func readNodeID(path string) (string, error) {
	name, err := iscsi.ReadInitiatorName(path)
	if err != nil {
		return "", err
	}

	err = iqn.Validate(name)
	if err != nil {
		return "", fmt.Errorf("initiator name in %s: %w", path, err)
	}

	if len(name) > maxNodeIDBytes {
		return "", fmt.Errorf("initiator name in %s exceeds %d bytes", path, maxNodeIDBytes)
	}

	return name, nil
}

func newLogger(common commonFlags, out io.Writer) (*slog.Logger, error) {
	if len(common.driverName) > maxDriverName || !driverNameRE.MatchString(common.driverName) {
		return nil, fmt.Errorf("%w: invalid driver name %q", errUsage, common.driverName)
	}

	var level slog.Level

	err := level.UnmarshalText([]byte(common.logLevel))
	if err != nil {
		return nil, fmt.Errorf("%w: log level: %w", errUsage, err)
	}

	return slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level})), nil
}

// ServeOptions are the services and settings of [Serve].
type ServeOptions struct {
	Endpoint   string
	Logger     *slog.Logger
	Identity   csi.IdentityServer
	Controller csi.ControllerServer
	Node       csi.NodeServer
	// MetricsListener serves Registry when both are set. Registry alone still records gRPC metrics.
	MetricsListener net.Listener
	Registry        *prometheus.Registry
}

// Serve serves the CSI services on the UNIX socket of opts.Endpoint until ctx is canceled.
func Serve(ctx context.Context, opts ServeOptions) error {
	lis, err := listen(ctx, opts.Endpoint)
	if err != nil {
		return err
	}

	return ServeListener(ctx, lis, opts)
}

func listen(ctx context.Context, endpoint string) (net.Listener, error) {
	path, ok := strings.CutPrefix(endpoint, "unix://")
	if !ok || path == "" {
		return nil, fmt.Errorf("%w: endpoint %q must be unix:///path", errUsage, endpoint)
	}

	// A socket left by a previous process would make listening fail after a crash.
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("remove stale socket: %w", err)
	}

	var lc net.ListenConfig

	lis, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	return lis, nil
}

// ServeListener serves the CSI services on lis, and metrics when configured, until ctx is canceled.
// If either server fails, the other is stopped too.
func ServeListener(ctx context.Context, lis net.Listener, opts ServeOptions) error {
	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error { return serveCSI(gctx, lis, opts) })

	if opts.MetricsListener != nil && opts.Registry != nil {
		g.Go(func() error { return metrics.Serve(gctx, opts.MetricsListener, opts.Registry) })
	}

	err := g.Wait()
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

func serveCSI(ctx context.Context, lis net.Listener, opts ServeOptions) error {
	var interceptors []grpc.UnaryServerInterceptor

	if opts.Registry != nil {
		subsystem := "node"
		if opts.Controller != nil {
			subsystem = "controller"
		}

		// Outermost, so that requests rejected or recovered by the other interceptor are counted too.
		interceptors = append(interceptors, metrics.NewGRPC(opts.Registry, subsystem).UnaryInterceptor())
	}

	interceptors = append(interceptors, driver.UnaryInterceptor(opts.Logger))
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(interceptors...))
	csi.RegisterIdentityServer(srv, opts.Identity)

	if opts.Controller != nil {
		csi.RegisterControllerServer(srv, opts.Controller)
	}

	if opts.Node != nil {
		csi.RegisterNodeServer(srv, opts.Node)
	}

	served := make(chan error, 1)

	go func() { served <- srv.Serve(lis) }()

	opts.Logger.InfoContext(ctx, "CSI driver started",
		slog.String("address", lis.Addr().String()),
		slog.String("version", Version()),
		slog.Bool("controller", opts.Controller != nil),
		slog.Bool("node", opts.Node != nil))

	var serveErr error

	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}

	stopped := make(chan struct{})

	go func() {
		srv.GracefulStop()
		close(stopped)
	}()

	timer := time.NewTimer(shutdownTimeout)
	defer timer.Stop()

	select {
	case <-stopped:
	case <-timer.C:
		srv.Stop()
		<-stopped
	}

	if serveErr == nil {
		serveErr = <-served
	}

	opts.Logger.InfoContext(ctx, "CSI driver stopped")

	return serveErr
}
