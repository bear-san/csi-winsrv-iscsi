// Package fake provides an in-memory iSCSI initiator for node tests.
package fake

import (
	"context"
	"slices"
	"sync"
)

// Op names an operation for error injection.
type Op string

// Operations of the initiator.
const (
	OpLogin  Op = "Login"
	OpLogout Op = "Logout"
)

// Session is a target logged in to through a portal.
type Session struct {
	Target string
	Portal string
}

// Initiator is an in-memory initiator that tracks sessions.
type Initiator struct {
	onLogin func(Session)

	mu       sync.Mutex
	sessions []Session
	errors   map[Op]func(Session) error
}

// New returns an Initiator. onLogin, when not nil, runs after every successful login,
// which lets tests create the device that a real login makes udev create.
func New(onLogin func(Session)) *Initiator {
	return &Initiator{onLogin: onLogin, errors: make(map[Op]func(Session) error)}
}

// SetError makes op return fn's result for each session until fn is set to nil.
func (i *Initiator) SetError(op Op, fn func(Session) error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.errors[op] = fn
}

// Sessions returns the current sessions.
func (i *Initiator) Sessions() []Session {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.sessions)
}

// Login logs in to target through portal. Logging in again is a no-op.
func (i *Initiator) Login(_ context.Context, target, portal string) error {
	s := Session{Target: target, Portal: portal}

	err := i.inject(OpLogin, s)
	if err != nil {
		return err
	}

	i.mu.Lock()
	if !slices.Contains(i.sessions, s) {
		i.sessions = append(i.sessions, s)
	}
	i.mu.Unlock()

	if i.onLogin != nil {
		i.onLogin(s)
	}

	return nil
}

// Logout ends the session to target through portal, if any.
func (i *Initiator) Logout(_ context.Context, target, portal string) error {
	s := Session{Target: target, Portal: portal}

	err := i.inject(OpLogout, s)
	if err != nil {
		return err
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	i.sessions = slices.DeleteFunc(i.sessions, func(x Session) bool { return x == s })

	return nil
}

func (i *Initiator) inject(op Op, s Session) error {
	i.mu.Lock()
	fn := i.errors[op]
	i.mu.Unlock()

	if fn == nil {
		return nil
	}

	return fn(s)
}
