package powershell

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestEncodeCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		script string
		want   []byte
	}{
		{script: "a", want: []byte{'a', 0}},
		{script: "あ", want: []byte{0x42, 0x30}},
		// Characters outside the BMP must become a UTF-16 surrogate pair.
		{script: "𝄞", want: []byte{0x34, 0xd8, 0x1e, 0xdd}},
	}

	for _, tt := range tests {
		got, err := base64.StdEncoding.DecodeString(encodeCommand(tt.script))
		if err != nil {
			t.Fatal(err)
		}

		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("encodeCommand(%q) mismatch (-want +got):\n%s", tt.script, diff)
		}
	}
}

func TestCommandArgs(t *testing.T) {
	t.Parallel()

	got := commandArgs("x")
	want := []string{
		"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", encodeCommand("x"),
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("commandArgs() mismatch (-want +got):\n%s", diff)
	}
}

func TestTruncate(t *testing.T) {
	t.Parallel()

	if got := truncate("short"); got != "short" {
		t.Errorf("truncate(short) = %q", got)
	}

	long := strings.Repeat("x", maxErrorLen+1)
	if got := truncate(long); len(got) != maxErrorLen+len("...") {
		t.Errorf("len(truncate(long)) = %d", len(got))
	}
}

func TestParseOutput(t *testing.T) {
	t.Parallel()

	stdout := "noise\r\n" + resultMarker + base64.StdEncoding.EncodeToString([]byte(`{"ok":true,"result":1}`)) + "\r\n"

	env, err := parseOutput([]byte(stdout))
	if err != nil {
		t.Fatalf("parseOutput() error = %v", err)
	}

	if !env.OK || string(env.Result) != "1" {
		t.Errorf("parseOutput() = %+v", env)
	}
}

func TestNew_AllScriptsFitOnCommandLine(t *testing.T) {
	t.Parallel()

	c, err := New(ExecRunner{}, nil)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if len(c.scripts) != 17 {
		t.Errorf("built %d scripts, want 17", len(c.scripts))
	}
}

func writeExecutable(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "fake-powershell")

	err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestExecRunner_Run(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a stand-in for powershell.exe")
	}

	r := ExecRunner{Path: writeExecutable(t, "cat\n")}

	got, err := r.Run(t.Context(), "script", []byte("input"))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if string(got) != "input" {
		t.Errorf("Run() = %q, want stdin echoed", got)
	}
}

func TestExecRunner_RunFailure(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a stand-in for powershell.exe")
	}

	r := ExecRunner{Path: writeExecutable(t, "echo partial\necho broken >&2\nexit 3\n")}

	got, err := r.Run(t.Context(), "script", nil)
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("Run() error = %v, want stderr in the error", err)
	}

	if string(got) != "partial\n" {
		t.Errorf("Run() stdout = %q, want partial output", got)
	}
}
