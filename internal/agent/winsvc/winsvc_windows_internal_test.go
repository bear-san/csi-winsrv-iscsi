//go:build windows

package winsvc

import (
	"context"
	"errors"
	"sync"
	"testing"

	"golang.org/x/sys/windows/svc"
)

var errRun = errors.New("run failed")

type recordingLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *recordingLog) Info(_ uint32, msg string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.msgs = append(l.msgs, "info: "+msg)

	return nil
}

func (l *recordingLog) Error(_ uint32, msg string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.msgs = append(l.msgs, "error: "+msg)

	return nil
}

func execute(h *handler, requests chan svc.ChangeRequest) (chan svc.Status, chan [2]any) {
	changes := make(chan svc.Status, 8)
	result := make(chan [2]any, 1)

	go func() {
		specific, code := h.Execute(nil, requests, changes)
		result <- [2]any{specific, code}
	}()

	return changes, result
}

func TestHandler_StopCancelsRun(t *testing.T) {
	t.Parallel()

	log := &recordingLog{}
	h := &handler{run: func(ctx context.Context) error {
		<-ctx.Done()

		return nil
	}, log: log}

	requests := make(chan svc.ChangeRequest)
	changes, result := execute(h, requests)

	if s := <-changes; s.State != svc.StartPending {
		t.Fatalf("first state = %v, want StartPending", s.State)
	}

	if s := <-changes; s.State != svc.Running || s.Accepts&svc.AcceptStop == 0 {
		t.Fatalf("second state = %+v, want Running accepting Stop", s)
	}

	requests <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: svc.Status{State: svc.Running}}

	if s := <-changes; s.State != svc.Running {
		t.Errorf("Interrogate reply = %v, want Running", s.State)
	}

	requests <- svc.ChangeRequest{Cmd: svc.Stop}

	if s := <-changes; s.State != svc.StopPending {
		t.Errorf("state after Stop = %v, want StopPending", s.State)
	}

	if r := <-result; r[0] != false || r[1] != uint32(0) {
		t.Errorf("Execute() = %v, want false, 0", r)
	}
}

func TestHandler_RunFailure(t *testing.T) {
	t.Parallel()

	log := &recordingLog{}
	h := &handler{run: func(context.Context) error { return errRun }, log: log}

	_, result := execute(h, make(chan svc.ChangeRequest))

	if r := <-result; r[0] != true || r[1] != uint32(exitFailure) {
		t.Errorf("Execute() = %v, want true, %d", r, exitFailure)
	}

	log.mu.Lock()
	defer log.mu.Unlock()

	if len(log.msgs) == 0 || log.msgs[len(log.msgs)-1] != "error: service stopped with an error: run failed" {
		t.Errorf("event log = %v", log.msgs)
	}
}
