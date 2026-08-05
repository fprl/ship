package gateway

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ship/internal/protocol"
	"ship/internal/records"
)

func TestRunPreReceiveRefPolicy(t *testing.T) {
	zero := strings.Repeat("0", 40)
	validOld := zero
	validNew := strings.Repeat("a", 40)
	validID := strings.Repeat("b", 20)
	tests := []struct {
		name string
		line string
	}{
		{"foreign namespace", validOld + " " + validNew + " refs/heads/main\n"},
		{"delete", validNew + " " + zero + " refs/ship/upload/" + validID + "\n"},
		{"update existing ref", validNew + " " + strings.Repeat("c", 40) + " refs/ship/upload/" + validID + "\n"},
		{"malformed id", validOld + " " + validNew + " refs/ship/upload/bad\n"},
		{"multi-ref", validOld + " " + validNew + " refs/ship/upload/" + validID + "\n" + validOld + " " + validNew + " refs/ship/upload/" + strings.Repeat("c", 20) + "\n"},
		{"empty push", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if err := RunPreReceive(strings.NewReader(tc.line), &stderr); err == nil || !IsRefPolicyViolation(err) {
				t.Fatalf("error = %v", err)
			}
			if !strings.HasPrefix(stderr.String(), "ship: ") {
				t.Fatalf("stderr = %q, want ship prefix", stderr.String())
			}
		})
	}
	var stderr bytes.Buffer
	if err := RunPreReceive(strings.NewReader(validOld+" "+validNew+" refs/ship/upload/"+validID+"\n"), &stderr); err != nil {
		t.Fatalf("valid create refused: %v, stderr=%q", err, stderr.String())
	}
}

func TestRunForcedCommandGatewayAndAllowlist(t *testing.T) {
	root := t.TempDir()
	setupGitApp(t, root)
	t.Setenv("SSH_ORIGINAL_COMMAND", "")
	var stdout, stderr bytes.Buffer
	if err := RunForcedCommand("m_bootstrap", strings.NewReader(string(requestForGitTest(t))), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var response protocol.Response
	response, err := protocol.DecodeResponse(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if response.OK || response.Error.Code != protocol.CodeNotFound {
		t.Fatalf("gateway response = %#v", response)
	}

	fakeBin := t.TempDir()
	marker := filepath.Join(fakeBin, "invoked")
	git := filepath.Join(fakeBin, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin)
	for _, command := range []string{"git-upload-pack 'appa'", "arbitrary-command"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("SSH_ORIGINAL_COMMAND", command)
			stdout.Reset()
			stderr.Reset()
			err := RunForcedCommand("m_bootstrap", strings.NewReader(""), &stdout, &stderr)
			if err == nil || !IsUnsupportedVerb(err) || !strings.HasPrefix(stderr.String(), "ship: ") {
				t.Fatalf("error=%v stderr=%q", err, stderr.String())
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("git was invoked, stat=%v", err)
			}
		})
	}
}

func TestRunForcedCommandReceivePackAuthorizesBeforeGit(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-receive-pack 'appa'")
	var stdout, stderr bytes.Buffer
	if err := RunForcedCommand("m_missing", strings.NewReader("pack"), &stdout, &stderr); err == nil || !strings.HasPrefix(stderr.String(), "ship: ") {
		t.Fatalf("unknown member error=%v stderr=%q", err, stderr.String())
	}
	setupGitApp(t, root)
	stdout.Reset()
	stderr.Reset()
	if err := RunForcedCommand("m_bootstrap", strings.NewReader("pack"), &stdout, &stderr); err == nil || !strings.Contains(stderr.String(), "ship: App not found") {
		t.Fatalf("unknown App error=%v stderr=%q", err, stderr.String())
	}
}

func setupGitApp(t *testing.T, root string) {
	t.Helper()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(fixedTime()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
}

func requestForGitTest(t *testing.T) []byte {
	t.Helper()
	return request(t, "app.inspect", "missing", protocol.AppInspectArgs{Name: "missing"})
}
