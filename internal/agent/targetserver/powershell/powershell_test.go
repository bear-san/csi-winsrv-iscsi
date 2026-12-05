package powershell_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	diskPath   = `D:\csi\pvc-1.vhdx`
	targetName = "pvc-1"
)

var errRunner = errors.New("runner failed")

type call struct {
	script string
	params map[string]any
}

// fakeRunner replays canned stdout and records what the client sent.
type fakeRunner struct {
	stdout string
	err    error
	calls  []call
}

func (r *fakeRunner) Run(_ context.Context, script string, stdin []byte) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(string(stdin))
	if err != nil {
		return nil, err
	}

	var params map[string]any
	if err = json.Unmarshal(decoded, &params); err != nil {
		return nil, err
	}

	r.calls = append(r.calls, call{script: script, params: params})

	return []byte(r.stdout), r.err
}

func output(t *testing.T, env map[string]any) string {
	t.Helper()

	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}

	return "WARNING: noise from a module\r\n##CSI-WINSRV-ISCSI-RESULT##" +
		base64.StdEncoding.EncodeToString(b) + "\r\n"
}

func ok(t *testing.T, result any) string {
	t.Helper()

	return output(t, map[string]any{"ok": true, "result": result})
}

func newClient(t *testing.T, stdout string) (*powershell.Client, *fakeRunner) {
	t.Helper()

	r := &fakeRunner{stdout: stdout}

	c, err := powershell.New(r, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	return c, r
}

func assertCall(t *testing.T, r *fakeRunner, cmdlet string, params map[string]any) {
	t.Helper()

	if len(r.calls) != 1 {
		t.Fatalf("runner called %d times, want 1", len(r.calls))
	}

	got := r.calls[0]
	if !strings.Contains(got.script, "function Invoke-CsiOperation") {
		t.Error("script does not include the prelude")
	}

	if !strings.Contains(got.script, "ComputerName'] = 'localhost'") {
		t.Error("script does not direct the IscsiTarget cmdlets to localhost")
	}

	if !strings.Contains(got.script, cmdlet) {
		t.Errorf("script does not call %s", cmdlet)
	}

	if diff := cmp.Diff(params, got.params); diff != "" {
		t.Errorf("params mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_CheckPrerequisites(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.CheckPrerequisites(t.Context()); err != nil {
		t.Fatalf("CheckPrerequisites() error = %v", err)
	}

	assertCall(t, r, "Get-WindowsFeature -Name FS-iSCSITarget-Server", map[string]any{})
}

func TestClient_GetPortals(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, map[string]any{
		"portals": []map[string]any{{"address": "192.0.2.10", "port": 3260}},
	}))

	got, err := c.GetPortals(t.Context())
	if err != nil {
		t.Fatalf("GetPortals() error = %v", err)
	}

	want := []targetserver.Portal{{Address: "192.0.2.10", Port: 3260}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetPortals() mismatch (-want +got):\n%s", diff)
	}

	assertCall(t, r, "Get-IscsiTargetServerSetting", map[string]any{})
}

func diskResult() map[string]any {
	return map[string]any{
		"path":        diskPath,
		"sizeBytes":   "18446744073709551615",
		"description": "csi-winsrv-iscsi/v1 name=pvc-1",
		"diskType":    "Fixed",
	}
}

func TestClient_GetVirtualDisk(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, diskResult()))

	got, err := c.GetVirtualDisk(t.Context(), diskPath)
	if err != nil {
		t.Fatalf("GetVirtualDisk() error = %v", err)
	}

	want := &targetserver.VirtualDisk{
		Path:        diskPath,
		SizeBytes:   18446744073709551615,
		Description: "csi-winsrv-iscsi/v1 name=pvc-1",
		DiskType:    targetserver.DiskTypeFixed,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetVirtualDisk() mismatch (-want +got):\n%s", diff)
	}

	assertCall(t, r, "Find-CsiVirtualDisk $Params.path", map[string]any{"path": diskPath})
}

func TestClient_NewVirtualDisk(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, diskResult()))

	_, err := c.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{
		Path:        diskPath,
		SizeBytes:   1 << 30,
		Description: "csi-winsrv-iscsi/v1 name=pvc-1",
		Fixed:       true,
	})
	if err != nil {
		t.Fatalf("NewVirtualDisk() error = %v", err)
	}

	assertCall(t, r, "New-IscsiVirtualDisk @arguments", map[string]any{
		"path":        diskPath,
		"sizeBytes":   "1073741824",
		"description": "csi-winsrv-iscsi/v1 name=pvc-1",
		"fixed":       true,
	})
}

func TestClient_RemoveVirtualDisk(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.RemoveVirtualDisk(t.Context(), diskPath); err != nil {
		t.Fatalf("RemoveVirtualDisk() error = %v", err)
	}

	assertCall(t, r, "Remove-IscsiVirtualDisk -Path $Params.path", map[string]any{"path": diskPath})
}

func TestClient_DeleteFile(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.DeleteFile(t.Context(), diskPath); err != nil {
		t.Fatalf("DeleteFile() error = %v", err)
	}

	assertCall(t, r, "Remove-Item -LiteralPath $Params.path", map[string]any{"path": diskPath})
}

func targetResult() map[string]any {
	return map[string]any{
		"name":         targetName,
		"iqn":          "iqn.1991-05.com.microsoft:srv-pvc-1-target",
		"description":  "csi-winsrv-iscsi/v1 name=pvc-1",
		"initiatorIds": []map[string]any{{"method": "IQN", "value": "iqn.2004-10.com.ubuntu:01:a"}},
		"lunMappings":  []map[string]any{{"path": diskPath, "lun": 0}},
		"connected":    true,
		"chapEnabled":  true,
	}
}

func TestClient_GetTarget(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, targetResult()))

	got, err := c.GetTarget(t.Context(), targetName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	want := &targetserver.Target{
		Name:         targetName,
		IQN:          "iqn.1991-05.com.microsoft:srv-pvc-1-target",
		Description:  "csi-winsrv-iscsi/v1 name=pvc-1",
		InitiatorIDs: []targetserver.InitiatorID{{Method: "IQN", Value: "iqn.2004-10.com.ubuntu:01:a"}},
		LUNMappings:  []targetserver.LUNMapping{{Path: diskPath, LUN: 0}},
		Connected:    true,
		ChapEnabled:  true,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetTarget() mismatch (-want +got):\n%s", diff)
	}

	assertCall(t, r, "Find-CsiTarget $Params.name", map[string]any{"name": targetName})
}

func TestClient_NewTarget(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, targetResult()))

	if _, err := c.NewTarget(t.Context(), targetName, "desc"); err != nil {
		t.Fatalf("NewTarget() error = %v", err)
	}

	assertCall(t, r, "New-IscsiServerTarget -TargetName $Params.name", map[string]any{
		"name":        targetName,
		"description": "desc",
	})
}

func TestClient_SetTargetInitiators(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ids  []targetserver.InitiatorID
		want []any
	}{
		{
			name: "one initiator",
			ids:  []targetserver.InitiatorID{{Method: "IQN", Value: "iqn.2004-10.com.ubuntu:01:a"}},
			want: []any{"IQN:iqn.2004-10.com.ubuntu:01:a"},
		},
		{name: "nil clears the list", ids: nil, want: []any{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, r := newClient(t, ok(t, nil))

			if err := c.SetTargetInitiators(t.Context(), targetName, tt.ids); err != nil {
				t.Fatalf("SetTargetInitiators() error = %v", err)
			}

			assertCall(t, r, "-InitiatorIds $ids", map[string]any{"name": targetName, "initiatorIds": tt.want})
		})
	}
}

func TestClient_SetTargetChap(t *testing.T) {
	t.Parallel()

	initiator := chap.Credential{Username: "node", Secret: "secret-aaaaaa"}
	target := chap.Credential{Username: "target", Secret: "secret-bbbbbb"}

	tests := map[string]struct {
		auth chap.Auth
		want map[string]any
	}{
		"disabled": {auth: chap.Auth{}, want: map[string]any{"name": targetName}},
		"one-way": {
			auth: chap.Auth{Initiator: initiator},
			want: map[string]any{
				"name": targetName,
				"chap": map[string]any{"username": "node", "secret": "secret-aaaaaa"},
			},
		},
		"mutual": {
			auth: chap.Auth{Initiator: initiator, Target: target},
			want: map[string]any{
				"name":        targetName,
				"chap":        map[string]any{"username": "node", "secret": "secret-aaaaaa"},
				"reverseChap": map[string]any{"username": "target", "secret": "secret-bbbbbb"},
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, r := newClient(t, ok(t, nil))

			if err := c.SetTargetChap(t.Context(), targetName, tt.auth); err != nil {
				t.Fatalf("SetTargetChap() error = %v", err)
			}

			assertCall(t, r, "Set-IscsiServerTarget @settings", tt.want)
		})
	}
}

func TestClient_RemoveTarget(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.RemoveTarget(t.Context(), targetName); err != nil {
		t.Fatalf("RemoveTarget() error = %v", err)
	}

	assertCall(t, r, "Remove-IscsiServerTarget -TargetName $Params.name", map[string]any{"name": targetName})
}

func TestClient_AddLUNMapping(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); err != nil {
		t.Fatalf("AddLUNMapping() error = %v", err)
	}

	assertCall(t, r, "Add-IscsiVirtualDiskTargetMapping", map[string]any{
		"targetName": targetName, "path": diskPath, "lun": float64(0),
	})
}

func TestClient_RemoveLUNMapping(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.RemoveLUNMapping(t.Context(), targetName, diskPath); err != nil {
		t.Fatalf("RemoveLUNMapping() error = %v", err)
	}

	assertCall(t, r, "Remove-IscsiVirtualDiskTargetMapping", map[string]any{
		"targetName": targetName, "path": diskPath, "lun": float64(0),
	})
}

func TestClient_FailureCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		code string
		want error
	}{
		{code: "NotFound", want: targetserver.ErrNotFound},
		{code: "AlreadyExists", want: targetserver.ErrAlreadyExists},
		{code: "FailedPrecondition", want: targetserver.ErrPrerequisite},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			t.Parallel()

			c, _ := newClient(t, output(t, map[string]any{"ok": false, "code": tt.code, "message": "m"}))

			_, err := c.GetTarget(t.Context(), targetName)
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestClient_InternalFailure(t *testing.T) {
	t.Parallel()

	c, _ := newClient(t, output(t, map[string]any{"ok": false, "code": "Internal", "message": "WMI error"}))

	_, err := c.GetTarget(t.Context(), targetName)

	var opErr *powershell.OperationError
	if !errors.As(err, &opErr) {
		t.Fatalf("error = %v, want *OperationError", err)
	}

	if opErr.Op != "get-target" || opErr.Message != "WMI error" || errors.Unwrap(opErr) != nil {
		t.Errorf("OperationError = %+v", opErr)
	}

	if got, want := opErr.Error(), "get-target: Internal: WMI error"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestClient_MalformedOutput(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"no marker":  "something else\r\n",
		"bad base64": "##CSI-WINSRV-ISCSI-RESULT##***\r\n",
		"bad json":   "##CSI-WINSRV-ISCSI-RESULT##" + base64.StdEncoding.EncodeToString([]byte("{")) + "\r\n",
		"bad result": "##CSI-WINSRV-ISCSI-RESULT##" +
			base64.StdEncoding.EncodeToString([]byte(`{"ok":true,"result":{"sizeBytes":1}}`)),
		"empty": "",
	}

	for name, stdout := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, _ := newClient(t, stdout)

			if _, err := c.GetVirtualDisk(t.Context(), diskPath); err == nil {
				t.Error("GetVirtualDisk() error = nil, want a decode error")
			}
		})
	}
}

func TestClient_RunnerError(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{err: errRunner}

	c, err := powershell.New(r, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = c.GetTarget(t.Context(), targetName); !errors.Is(err, errRunner) {
		t.Errorf("GetTarget() error = %v, want runner error", err)
	}

	// A result written before the process failed still wins, because it carries the script's classification.
	r.stdout = output(t, map[string]any{"ok": false, "code": "NotFound", "message": "m"})

	if _, err = c.GetTarget(t.Context(), targetName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("GetTarget() error = %v, want ErrNotFound", err)
	}
}

func TestClient_UsesLastResult(t *testing.T) {
	t.Parallel()

	stdout := output(t, map[string]any{"ok": false, "code": "Internal", "message": "first"}) +
		ok(t, targetResult())
	c, _ := newClient(t, stdout)

	if _, err := c.GetTarget(t.Context(), targetName); err != nil {
		t.Errorf("GetTarget() error = %v, want the last result to be used", err)
	}
}

func TestClient_ResizeVirtualDisk(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, nil))

	if err := c.ResizeVirtualDisk(t.Context(), diskPath, 2<<30); err != nil {
		t.Fatalf("ResizeVirtualDisk() error = %v", err)
	}

	assertCall(t, r, "Resize-IscsiVirtualDisk -Path $Params.path", map[string]any{
		"path":      diskPath,
		"sizeBytes": "2147483648",
	})
}

func TestClient_ListVirtualDisks(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, map[string]any{"disks": []map[string]any{diskResult()}}))

	got, err := c.ListVirtualDisks(t.Context())
	if err != nil {
		t.Fatalf("ListVirtualDisks() error = %v", err)
	}

	if len(got) != 1 || got[0].Path != diskPath {
		t.Errorf("ListVirtualDisks() = %v", got)
	}

	assertCall(t, r, "Get-IscsiVirtualDisk", map[string]any{})
}

func TestClient_ListTargets(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, map[string]any{"targets": []map[string]any{targetResult()}}))

	got, err := c.ListTargets(t.Context())
	if err != nil {
		t.Fatalf("ListTargets() error = %v", err)
	}

	if len(got) != 1 || got[0].Name != targetName {
		t.Errorf("ListTargets() = %v", got)
	}

	assertCall(t, r, "Get-IscsiServerTarget", map[string]any{})
}

func TestClient_GetFreeSpace(t *testing.T) {
	t.Parallel()

	c, r := newClient(t, ok(t, map[string]any{"freeBytes": "18446744073709551615"}))

	got, err := c.GetFreeSpace(t.Context(), diskPath)
	if err != nil {
		t.Fatalf("GetFreeSpace() error = %v", err)
	}

	if got != 18446744073709551615 {
		t.Errorf("GetFreeSpace() = %d", got)
	}

	assertCall(t, r, "AvailableFreeSpace", map[string]any{"path": diskPath})
}

func TestClient_Observer(t *testing.T) {
	t.Parallel()

	type observed struct {
		op  string
		err error
	}

	var got []observed

	r := &fakeRunner{stdout: output(t, map[string]any{"ok": false, "code": "NotFound", "message": "absent"})}

	c, err := powershell.New(r, slog.New(slog.DiscardHandler), powershell.WithObserver(
		func(op string, _ time.Duration, err error) { got = append(got, observed{op: op, err: err}) },
	))
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.GetTarget(t.Context(), targetName)
	if !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("GetTarget() error = %v, want ErrNotFound", err)
	}

	if len(got) != 1 || got[0].op != "get-target" || !errors.Is(got[0].err, targetserver.ErrNotFound) {
		t.Errorf("observed %+v, want one get-target failing with ErrNotFound", got)
	}
}
