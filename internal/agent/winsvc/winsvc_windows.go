//go:build windows

package winsvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	// restartDelay paces automatic restarts so that a crash loop does not hammer the target server.
	restartDelay = 10 * time.Second
	// resetPeriod is how long the service must run before the failure count resets.
	resetPeriod = 24 * time.Hour
	// exitFailure is reported as the service-specific exit code when RunFunc fails.
	exitFailure = 1
	eventID     = 1
)

// IsService reports whether the process was started by the Service Control Manager.
func IsService() (bool, error) {
	ok, err := svc.IsWindowsService()
	if err != nil {
		return false, fmt.Errorf("detect windows service: %w", err)
	}

	return ok, nil
}

// Run runs fn as the service name until the Service Control Manager stops it.
func Run(name string, fn RunFunc) error {
	elog, err := eventlog.Open(name)
	if err != nil {
		return fmt.Errorf("open event log: %w", err)
	}

	defer func() { _ = elog.Close() }()

	err = svc.Run(name, &handler{run: fn, log: elog})
	if err != nil {
		return fmt.Errorf("run service %s: %w", name, err)
	}

	return nil
}

// Install registers the service to start automatically as LocalSystem and restart after failures.
func Install(opts InstallOptions) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to service manager: %w", err)
	}

	defer func() { _ = m.Disconnect() }()

	s, err := m.CreateService(opts.Name, opts.ExePath, mgr.Config{
		StartType:   mgr.StartAutomatic,
		DisplayName: opts.DisplayName,
		Description: opts.Description,
	}, opts.Args...)
	if err != nil {
		return fmt.Errorf("create service %s: %w", opts.Name, err)
	}

	defer func() { _ = s.Close() }()

	err = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: restartDelay},
		{Type: mgr.ServiceRestart, Delay: restartDelay},
		{Type: mgr.ServiceRestart, Delay: restartDelay},
	}, uint32(resetPeriod.Seconds()))
	if err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}

	err = eventlog.InstallAsEventCreate(opts.Name, eventlog.Error|eventlog.Warning|eventlog.Info)
	if err != nil {
		return errors.Join(fmt.Errorf("register event source: %w", err), s.Delete())
	}

	return nil
}

// Uninstall removes the service and its event source.
func Uninstall(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to service manager: %w", err)
	}

	defer func() { _ = m.Disconnect() }()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("open service %s: %w", name, err)
	}

	defer func() { _ = s.Close() }()

	err = s.Delete()
	if err != nil {
		return fmt.Errorf("delete service %s: %w", name, err)
	}

	err = eventlog.Remove(name)
	if err != nil {
		return fmt.Errorf("remove event source: %w", err)
	}

	return nil
}

type eventLogger interface {
	Info(eid uint32, msg string) error
	Error(eid uint32, msg string) error
}

type handler struct {
	run RunFunc
	log eventLogger
}

// Execute implements [svc.Handler].
func (h *handler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)

	go func() { done <- h.run(ctx) }()

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	_ = h.log.Info(eventID, "service started")

	for {
		select {
		case err := <-done:
			return h.stopped(err)
		case req := <-requests:
			// Only the commands accepted in the Running status are handled; the SCM sends no others.
			if req.Cmd == svc.Interrogate {
				changes <- req.CurrentStatus

				continue
			}

			if req.Cmd == svc.Stop || req.Cmd == svc.Shutdown {
				changes <- svc.Status{State: svc.StopPending}

				cancel()

				return h.stopped(<-done)
			}
		}
	}
}

func (h *handler) stopped(err error) (bool, uint32) {
	if err != nil {
		_ = h.log.Error(eventID, "service stopped with an error: "+err.Error())

		return true, exitFailure
	}

	_ = h.log.Info(eventID, "service stopped")

	return false, 0
}
