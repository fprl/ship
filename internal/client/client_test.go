package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ship/internal/protocol"
)

func TestNewRequestUsesRandomLowercaseBase32AndEmptyDigest(t *testing.T) {
	req, err := NewRequest("version.create", "", protocol.VersionCreateArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.RequestID) != 26 || req.RequestID != strings.ToLower(req.RequestID) || strings.Contains(req.RequestID, "=") {
		t.Fatalf("request id = %q, want 26 lowercase unpadded base32 characters", req.RequestID)
	}
	digest := sha256.Sum256(nil)
	if req.Protocol != protocol.Version || string(req.Args) != "{}" || req.BodyBytes != 0 || req.BodySHA256 != hex.EncodeToString(digest[:]) || req.ClientVersion != clientVersion {
		t.Fatalf("request = %#v", req)
	}
}

func TestDoUsesPinnedSSHAndReadsOneResponse(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "input")
	argsPath := filepath.Join(dir, "args")
	response := `{"protocol":1,"request_id":"response","ok":false,"error":{"code":"not_implemented","message":"not yet"}}`
	script := filepath.Join(dir, "ssh")
	contents := "#!/bin/sh\ncat > \"$SHIP_TEST_INPUT\"\nfor arg in \"$@\"; do printf '%s\\n' \"$arg\" >> \"$SHIP_TEST_ARGS\"; done\nprintf '%s\\n' '" + response + "'\n"
	if err := os.WriteFile(script, []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_TEST_INPUT", inputPath)
	t.Setenv("SHIP_TEST_ARGS", argsPath)
	old := SSHCommandPath
	SSHCommandPath = script
	t.Cleanup(func() { SSHCommandPath = old })
	req, err := NewRequest("app.create", "demo", protocol.AppCreateArgs{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Do(context.Background(), Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, req)
	if _, ok := err.(*EnvelopeError); !ok {
		t.Fatalf("error = %T %v, want envelope error", err, err)
	}
	if string(result.Raw) != response {
		t.Fatalf("raw = %q, want exact response line", result.Raw)
	}
	data, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	decoded, body, err := protocol.DecodeRequest(data)
	if err != nil || len(body) != 0 || decoded.Action != req.Action || decoded.App != req.App {
		t.Fatalf("request transport decode = %#v, %q, %v", decoded, body, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(args)
	for _, want := range []string{"-T\n", "BatchMode=yes\n", "IdentitiesOnly=yes\n", "StrictHostKeyChecking=yes\n", "UserKnownHostsFile=known_hosts\n", "-i\n", "identity\n", "root@example\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("ssh args %q missing %q", got, want)
		}
	}
}

func TestDoNamesMissingConnectionSettings(t *testing.T) {
	_, err := Do(context.Background(), Config{}, protocol.Request{})
	if err == nil || !strings.Contains(err.Error(), "--target") {
		t.Fatalf("error = %v", err)
	}
	_, err = Do(context.Background(), Config{Target: "x"}, protocol.Request{})
	if err == nil || !strings.Contains(err.Error(), "--known-hosts") {
		t.Fatalf("error = %v", err)
	}
	_, err = Do(context.Background(), Config{Target: "x", KnownHosts: "k"}, protocol.Request{})
	if err == nil || !strings.Contains(err.Error(), "--identity") {
		t.Fatalf("error = %v", err)
	}
}
