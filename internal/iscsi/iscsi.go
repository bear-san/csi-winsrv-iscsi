// Package iscsi drives the host's open-iscsi initiator through iscsiadm.
package iscsi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

// Exit codes of iscsiadm (open-iscsi include/iscsi_err.h).
const (
	// ExitSessionExists is returned when logging in to a target that already has a session.
	ExitSessionExists = 15
	// ExitNoObjectsFound is returned when no matching session or record exists.
	ExitNoObjectsFound = 21
)

// ExitError is a non-zero exit of iscsiadm.
type ExitError struct {
	Code   int
	Output string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("iscsiadm exited with %d: %s", e.Code, strings.TrimSpace(e.Output))
}

// Runner runs iscsiadm with args.
type Runner interface {
	Run(ctx context.Context, args ...string) error
}

// ExecRunner runs the host's iscsiadm.
type ExecRunner struct {
	// HostRoot is the host's root directory mounted into the container. iscsiadm is run under
	// chroot there so that it matches the host's iscsid. Empty runs iscsiadm directly.
	HostRoot string
}

// Run implements [Runner].
func (r ExecRunner) Run(ctx context.Context, args ...string) error {
	name, argv := "iscsiadm", args
	if r.HostRoot != "" {
		name, argv = "chroot", append([]string{r.HostRoot, "iscsiadm"}, args...)
	}

	out, err := exec.CommandContext(ctx, name, argv...).CombinedOutput()
	if err == nil {
		return nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return &ExitError{Code: exitErr.ExitCode(), Output: string(out)}
	}

	return fmt.Errorf("run iscsiadm: %w", err)
}

// Client performs idempotent initiator operations.
type Client struct {
	runner Runner
}

// New returns a Client.
func New(runner Runner) *Client {
	return &Client{runner: runner}
}

// Login ensures a node record for target through portal and a session on it.
// The record is set to manual startup because kubelet stages the volume again after a reboot.
// The zero auth logs in without CHAP.
func (c *Client) Login(ctx context.Context, target, portal string, auth chap.Auth) error {
	node := nodeArgs(target, portal)

	// V13: assumes "-o new" on an existing record exits with 15, like a login to an existing session.
	err := c.run(ctx, append(node, "--op", "new"), ExitSessionExists)
	if err != nil {
		return fmt.Errorf("create node record: %w", err)
	}

	for _, setting := range recordSettings(auth) {
		err = c.run(ctx, append(node, "--op", "update", "--name", setting[0], "--value", setting[1]))
		if err != nil {
			// The value is left out because it may be a secret.
			return fmt.Errorf("update %s of the node record: %w", setting[0], err)
		}
	}

	err = c.run(ctx, append(node, "--login"), ExitSessionExists)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}

	return nil
}

// Logout ends the session to target through portal and deletes its node record. Missing ones are ignored.
func (c *Client) Logout(ctx context.Context, target, portal string) error {
	node := nodeArgs(target, portal)

	err := c.run(ctx, append(node, "--logout"), ExitNoObjectsFound)
	if err != nil {
		return fmt.Errorf("logout: %w", err)
	}

	err = c.run(ctx, append(node, "--op", "delete"), ExitNoObjectsFound)
	if err != nil {
		return fmt.Errorf("delete node record: %w", err)
	}

	return nil
}

// Rescan makes the kernel re-read the LUNs of the session to target through portal, so that a grown
// LUN reports its new size.
func (c *Client) Rescan(ctx context.Context, target, portal string) error {
	// V5: assumes a node-mode rescan updates the capacity of an existing disk without a new login.
	err := c.run(ctx, append(nodeArgs(target, portal), "--rescan"))
	if err != nil {
		return fmt.Errorf("rescan: %w", err)
	}

	return nil
}

// recordSettings writes every CHAP field, emptying unused ones, so that a record left with other
// credentials by an earlier login is brought in line.
func recordSettings(auth chap.Auth) [][2]string {
	method := "None"
	if auth.Enabled() {
		method = "CHAP"
	}

	return [][2]string{
		{"node.startup", "manual"},
		{"node.session.auth.authmethod", method},
		{chap.KeyUsername, auth.Initiator.Username},
		{chap.KeyPassword, auth.Initiator.Secret},
		{chap.KeyUsernameIn, auth.Target.Username},
		{chap.KeyPasswordIn, auth.Target.Secret},
	}
}

func nodeArgs(target, portal string) []string {
	return []string{"--mode", "node", "--targetname", target, "--portal", portal}
}

func (c *Client) run(ctx context.Context, args []string, ignore ...int) error {
	err := c.runner.Run(ctx, args...)

	if exitErr, ok := errors.AsType[*ExitError](err); ok && slices.Contains(ignore, exitErr.Code) {
		return nil
	}

	return err
}

// DefaultByPathDir is where udev links iSCSI LUNs by portal, target, and LUN.
const DefaultByPathDir = "/dev/disk/by-path"

// DevicePath returns the udev by-path link of a LUN, which stays stable unlike /dev/sdX.
// It is a Linux path, so it is joined with slashes whatever the OS running the code.
// V14: assumes IPv6 portals keep their brackets in the link name.
func DevicePath(byPathDir, portal, target string, lun uint32) string {
	name := "ip-" + portal + "-iscsi-" + target + "-lun-" + strconv.FormatUint(uint64(lun), 10)

	return path.Join(byPathDir, name)
}

// ErrNoInitiatorName is returned when the initiator name file has no InitiatorName line.
var ErrNoInitiatorName = errors.New("no InitiatorName in the initiator name file")

// ReadInitiatorName returns the InitiatorName in an open-iscsi initiatorname.iscsi file.
func ReadInitiatorName(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read initiator name: %w", err)
	}

	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}

		if name, ok := strings.CutPrefix(line, "InitiatorName="); ok {
			return strings.TrimSpace(name), nil
		}
	}

	return "", fmt.Errorf("%w: %s", ErrNoInitiatorName, path)
}
