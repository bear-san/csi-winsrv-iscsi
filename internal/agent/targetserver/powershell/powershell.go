// Package powershell implements [targetserver.Client] with the IscsiTarget PowerShell module.
package powershell

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

//go:embed scripts/*.ps1
var scripts embed.FS

const (
	resultMarker = "##CSI-WINSRV-ISCSI-RESULT##"
	// maxCommandLine is the CreateProcess limit; -EncodedCommand must fit in it.
	maxCommandLine = 32767
	// waitDelay bounds how long a killed powershell.exe may keep its pipes open.
	waitDelay   = 5 * time.Second
	maxErrorLen = 2048

	utf16UnitBytes = 2
)

const (
	opCheckPrerequisites  = "check-prerequisites"
	opGetPortals          = "get-portals"
	opGetVirtualDisk      = "get-virtual-disk"
	opNewVirtualDisk      = "new-virtual-disk"
	opRemoveVirtualDisk   = "remove-virtual-disk"
	opDeleteFile          = "delete-file"
	opResizeVirtualDisk   = "resize-virtual-disk"
	opListVirtualDisks    = "list-virtual-disks"
	opGetFreeSpace        = "get-free-space"
	opListTargets         = "list-targets"
	opGetTarget           = "get-target"
	opNewTarget           = "new-target"
	opSetTargetInitiators = "set-target-initiators"
	opSetTargetChap       = "set-target-chap"
	opRemoveTarget        = "remove-target"
	opAddLUNMapping       = "add-lun-mapping"
	opRemoveLUNMapping    = "remove-lun-mapping"
)

// OperationError is a failure reported by a script.
type OperationError struct {
	Op      string
	Code    string
	Message string
}

// Error implements error.
func (e *OperationError) Error() string {
	return fmt.Sprintf("%s: %s: %s", e.Op, e.Code, e.Message)
}

// Unwrap maps script failure codes to [targetserver] sentinel errors.
func (e *OperationError) Unwrap() error {
	switch e.Code {
	case "NotFound":
		return targetserver.ErrNotFound
	case "AlreadyExists":
		return targetserver.ErrAlreadyExists
	case "FailedPrecondition":
		return targetserver.ErrPrerequisite
	default:
		return nil
	}
}

// Runner executes a PowerShell script with stdin and returns its stdout.
type Runner interface {
	Run(ctx context.Context, script string, stdin []byte) ([]byte, error)
}

// ExecRunner runs scripts in a new powershell.exe process.
type ExecRunner struct {
	// Path defaults to powershell.exe, the Windows PowerShell 5.1 that ships the IscsiTarget module.
	Path string
}

// Run implements [Runner].
func (r ExecRunner) Run(ctx context.Context, script string, stdin []byte) ([]byte, error) {
	path := r.Path
	if path == "" {
		path = "powershell.exe"
	}

	cmd := exec.CommandContext(ctx, path, commandArgs(script)...)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.WaitDelay = waitDelay

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// stdout is returned too because a result may have been written before the failure.
		return stdout.Bytes(), fmt.Errorf("run %s: %w: %s", path, err, truncate(stderr.String()))
	}

	return stdout.Bytes(), nil
}

// Client implements [targetserver.Client].
type Client struct {
	runner  Runner
	logger  *slog.Logger
	scripts map[string]string
	observe Observer
}

// Observer is told the outcome of every operation, for example to record metrics.
type Observer func(op string, elapsed time.Duration, err error)

// Option configures a [Client].
type Option func(*Client)

// WithObserver makes the client report every operation to observe.
func WithObserver(observe Observer) Option {
	return func(c *Client) { c.observe = observe }
}

var _ targetserver.Client = (*Client)(nil)

// New returns a Client that runs scripts with runner.
func New(runner Runner, logger *slog.Logger, opts ...Option) (*Client, error) {
	prelude, err := scripts.ReadFile("scripts/prelude.ps1")
	if err != nil {
		return nil, fmt.Errorf("read prelude: %w", err)
	}

	ops := []string{
		opCheckPrerequisites, opGetPortals, opGetVirtualDisk, opNewVirtualDisk, opRemoveVirtualDisk, opDeleteFile,
		opResizeVirtualDisk, opListVirtualDisks, opGetFreeSpace,
		opGetTarget, opNewTarget, opSetTargetInitiators, opSetTargetChap, opRemoveTarget, opListTargets,
		opAddLUNMapping, opRemoveLUNMapping,
	}

	built := make(map[string]string, len(ops))

	for _, op := range ops {
		body, readErr := scripts.ReadFile("scripts/" + op + ".ps1")
		if readErr != nil {
			return nil, fmt.Errorf("read script %s: %w", op, readErr)
		}

		script := string(prelude) + "\nInvoke-CsiOperation {\n" + string(body) + "}\n"
		if n := len(strings.Join(commandArgs(script), " ")); n >= maxCommandLine {
			return nil, fmt.Errorf(
				"script %s is %d characters on the command line, over the limit of %d",
				op,
				n,
				maxCommandLine,
			)
		}

		built[op] = script
	}

	c := &Client{runner: runner, logger: logger, scripts: built}
	for _, opt := range opts {
		opt(c)
	}

	return c, nil
}

// CheckPrerequisites implements [targetserver.Client].
func (c *Client) CheckPrerequisites(ctx context.Context) error {
	_, err := c.run(ctx, opCheckPrerequisites, struct{}{})

	return err
}

// GetPortals implements [targetserver.Client].
func (c *Client) GetPortals(ctx context.Context) ([]targetserver.Portal, error) {
	type result struct {
		Portals []targetserver.Portal `json:"portals"`
	}

	r, err := invoke[result](ctx, c, opGetPortals, struct{}{})
	if err != nil {
		return nil, err
	}

	return r.Portals, nil
}

// GetVirtualDisk implements [targetserver.Client].
func (c *Client) GetVirtualDisk(ctx context.Context, path string) (*targetserver.VirtualDisk, error) {
	return invoke[*targetserver.VirtualDisk](ctx, c, opGetVirtualDisk, pathParams{Path: path})
}

// NewVirtualDisk implements [targetserver.Client].
func (c *Client) NewVirtualDisk(
	ctx context.Context,
	opts targetserver.NewVirtualDiskOptions,
) (*targetserver.VirtualDisk, error) {
	return invoke[*targetserver.VirtualDisk](ctx, c, opNewVirtualDisk, newVirtualDiskParams{
		Path:        opts.Path,
		SizeBytes:   strconv.FormatUint(opts.SizeBytes, 10),
		Description: opts.Description,
		Fixed:       opts.Fixed,
	})
}

// RemoveVirtualDisk implements [targetserver.Client].
func (c *Client) RemoveVirtualDisk(ctx context.Context, path string) error {
	_, err := c.run(ctx, opRemoveVirtualDisk, pathParams{Path: path})

	return err
}

// DeleteFile implements [targetserver.Client].
func (c *Client) DeleteFile(ctx context.Context, path string) error {
	_, err := c.run(ctx, opDeleteFile, pathParams{Path: path})

	return err
}

// ResizeVirtualDisk implements [targetserver.Client].
func (c *Client) ResizeVirtualDisk(ctx context.Context, path string, sizeBytes uint64) error {
	_, err := c.run(ctx, opResizeVirtualDisk, resizeParams{Path: path, SizeBytes: strconv.FormatUint(sizeBytes, 10)})

	return err
}

// ListVirtualDisks implements [targetserver.Client].
func (c *Client) ListVirtualDisks(ctx context.Context) ([]targetserver.VirtualDisk, error) {
	type result struct {
		Disks []targetserver.VirtualDisk `json:"disks"`
	}

	r, err := invoke[result](ctx, c, opListVirtualDisks, struct{}{})
	if err != nil {
		return nil, err
	}

	return r.Disks, nil
}

// GetFreeSpace implements [targetserver.Client].
func (c *Client) GetFreeSpace(ctx context.Context, path string) (uint64, error) {
	type result struct {
		// A string avoids precision loss for UInt64 in JSON.
		FreeBytes uint64 `json:"freeBytes,string"`
	}

	r, err := invoke[result](ctx, c, opGetFreeSpace, pathParams{Path: path})
	if err != nil {
		return 0, err
	}

	return r.FreeBytes, nil
}

// ListTargets implements [targetserver.Client].
func (c *Client) ListTargets(ctx context.Context) ([]targetserver.Target, error) {
	type result struct {
		Targets []targetserver.Target `json:"targets"`
	}

	r, err := invoke[result](ctx, c, opListTargets, struct{}{})
	if err != nil {
		return nil, err
	}

	return r.Targets, nil
}

// GetTarget implements [targetserver.Client].
func (c *Client) GetTarget(ctx context.Context, name string) (*targetserver.Target, error) {
	return invoke[*targetserver.Target](ctx, c, opGetTarget, nameParams{Name: name})
}

// NewTarget implements [targetserver.Client].
func (c *Client) NewTarget(ctx context.Context, name, description string) (*targetserver.Target, error) {
	return invoke[*targetserver.Target](ctx, c, opNewTarget, newTargetParams{Name: name, Description: description})
}

// SetTargetInitiators implements [targetserver.Client].
func (c *Client) SetTargetInitiators(ctx context.Context, name string, ids []targetserver.InitiatorID) error {
	// A non-nil slice serializes as [] rather than null, which the script would read as one empty entry.
	values := make([]string, 0, len(ids))
	for _, id := range ids {
		values = append(values, id.String())
	}

	_, err := c.run(ctx, opSetTargetInitiators, initiatorParams{Name: name, InitiatorIDs: values})

	return err
}

// SetTargetChap implements [targetserver.Client].
func (c *Client) SetTargetChap(ctx context.Context, name string, auth chap.Auth) error {
	params := chapParams{Name: name}

	// Zero credentials are left out so that the script reads them as "disable".
	if auth.Enabled() {
		params.Chap = &credentialParams{Username: auth.Initiator.Username, Secret: auth.Initiator.Secret}
	}

	if auth.Mutual() {
		params.ReverseChap = &credentialParams{Username: auth.Target.Username, Secret: auth.Target.Secret}
	}

	_, err := c.run(ctx, opSetTargetChap, params)

	return err
}

// RemoveTarget implements [targetserver.Client].
func (c *Client) RemoveTarget(ctx context.Context, name string) error {
	_, err := c.run(ctx, opRemoveTarget, nameParams{Name: name})

	return err
}

// AddLUNMapping implements [targetserver.Client].
func (c *Client) AddLUNMapping(ctx context.Context, targetName, path string, lun uint32) error {
	_, err := c.run(ctx, opAddLUNMapping, mappingParams{TargetName: targetName, Path: path, LUN: lun})

	return err
}

// RemoveLUNMapping implements [targetserver.Client].
func (c *Client) RemoveLUNMapping(ctx context.Context, targetName, path string) error {
	_, err := c.run(ctx, opRemoveLUNMapping, mappingParams{TargetName: targetName, Path: path})

	return err
}

type pathParams struct {
	Path string `json:"path"`
}

type resizeParams struct {
	Path      string `json:"path"`
	SizeBytes string `json:"sizeBytes"`
}

type nameParams struct {
	Name string `json:"name"`
}

type newVirtualDiskParams struct {
	Path        string `json:"path"`
	SizeBytes   string `json:"sizeBytes"`
	Description string `json:"description"`
	Fixed       bool   `json:"fixed"`
}

type newTargetParams struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type initiatorParams struct {
	Name         string   `json:"name"`
	InitiatorIDs []string `json:"initiatorIds"`
}

type credentialParams struct {
	Username string `json:"username"`
	Secret   string `json:"secret"`
}

type chapParams struct {
	Name        string            `json:"name"`
	Chap        *credentialParams `json:"chap,omitempty"`
	ReverseChap *credentialParams `json:"reverseChap,omitempty"`
}

type mappingParams struct {
	TargetName string `json:"targetName"`
	Path       string `json:"path"`
	LUN        uint32 `json:"lun"`
}

type envelope struct {
	OK      bool            `json:"ok"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Result  json.RawMessage `json:"result"`
}

func invoke[T any](ctx context.Context, c *Client, op string, params any) (T, error) {
	var zero T

	raw, err := c.run(ctx, op, params)
	if err != nil {
		return zero, err
	}

	var result T

	err = json.Unmarshal(raw, &result)
	if err != nil {
		return zero, fmt.Errorf("%s: decode result: %w", op, err)
	}

	return result, nil
}

func (c *Client) run(ctx context.Context, op string, params any) (json.RawMessage, error) {
	start := time.Now()
	result, err := c.runOnce(ctx, op, params)
	elapsed := time.Since(start)

	c.logger.DebugContext(ctx, "powershell operation finished",
		slog.String("op", op), slog.Duration("duration", elapsed))

	if c.observe != nil {
		c.observe(op, elapsed, err)
	}

	return result, err
}

func (c *Client) runOnce(ctx context.Context, op string, params any) (json.RawMessage, error) {
	input, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("%s: encode parameters: %w", op, err)
	}

	stdout, runErr := c.runner.Run(ctx, c.scripts[op], []byte(base64.StdEncoding.EncodeToString(input)))

	env, parseErr := parseOutput(stdout)
	if parseErr != nil {
		if runErr != nil {
			return nil, fmt.Errorf("%s: %w", op, runErr)
		}

		return nil, fmt.Errorf("%s: %w", op, parseErr)
	}

	if !env.OK {
		return nil, &OperationError{Op: op, Code: env.Code, Message: env.Message}
	}

	return env.Result, nil
}

func parseOutput(stdout []byte) (envelope, error) {
	var line string

	for l := range strings.Lines(string(stdout)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), resultMarker); ok {
			line = rest
		}
	}

	if line == "" {
		return envelope{}, fmt.Errorf("no result in output: %q", truncate(string(stdout)))
	}

	decoded, err := base64.StdEncoding.DecodeString(line)
	if err != nil {
		return envelope{}, fmt.Errorf("decode result: %w", err)
	}

	var env envelope

	err = json.Unmarshal(decoded, &env)
	if err != nil {
		return envelope{}, fmt.Errorf("decode result: %w", err)
	}

	return env, nil
}

func commandArgs(script string) []string {
	return []string{
		"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", encodeCommand(script),
	}
}

// encodeCommand produces the Base64 UTF-16LE form that -EncodedCommand expects, so that no quoting is involved.
func encodeCommand(script string) string {
	units := utf16.Encode([]rune(script))
	buf := make([]byte, 0, len(units)*utf16UnitBytes)

	for _, u := range units {
		buf = binary.LittleEndian.AppendUint16(buf, u)
	}

	return base64.StdEncoding.EncodeToString(buf)
}

func truncate(s string) string {
	if len(s) <= maxErrorLen {
		return s
	}

	return s[:maxErrorLen] + "..."
}
