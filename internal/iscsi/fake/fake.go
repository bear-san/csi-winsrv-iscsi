// Package fake provides an in-memory iSCSI initiator for node tests.
package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

// Op names an operation for error injection.
type Op string

// Operations of the initiator.
const (
	OpLogin  Op = "Login"
	OpLogout Op = "Logout"
	OpRescan Op = "Rescan"
)

// ErrNoSession is returned when rescanning a target without a session.
var ErrNoSession = errors.New("no session")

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
	auths    map[Session]chap.Auth
	rescans  []Session
	errors   map[Op]func(Session) error
}

// New returns an Initiator. onLogin, when not nil, runs after every successful login,
// which lets tests create the device that a real login makes udev create.
func New(onLogin func(Session)) *Initiator {
	return &Initiator{
		onLogin: onLogin,
		auths:   make(map[Session]chap.Auth),
		errors:  make(map[Op]func(Session) error),
	}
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

// Auth returns the CHAP configuration of the last login to target through portal.
func (i *Initiator) Auth(target, portal string) chap.Auth {
	i.mu.Lock()
	defer i.mu.Unlock()

	return i.auths[Session{Target: target, Portal: portal}]
}

// Login logs in to target through portal. Logging in again only updates the CHAP configuration.
func (i *Initiator) Login(_ context.Context, target, portal string, auth chap.Auth) error {
	s := Session{Target: target, Portal: portal}

	err := i.inject(OpLogin, s)
	if err != nil {
		return err
	}

	i.mu.Lock()
	if !slices.Contains(i.sessions, s) {
		i.sessions = append(i.sessions, s)
	}

	i.auths[s] = auth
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
	delete(i.auths, s)

	return nil
}

// Rescans returns the sessions rescanned so far, in order.
func (i *Initiator) Rescans() []Session {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.rescans)
}

// Rescan rescans the session to target through portal. It fails without a session, as iscsiadm does.
func (i *Initiator) Rescan(_ context.Context, target, portal string) error {
	s := Session{Target: target, Portal: portal}

	err := i.inject(OpRescan, s)
	if err != nil {
		return err
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	if !slices.Contains(i.sessions, s) {
		return fmt.Errorf("%w: %s through %s", ErrNoSession, target, portal)
	}

	i.rescans = append(i.rescans, s)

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
