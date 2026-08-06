package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	if req.Protocol != protocol.Version || string(req.Args) != `{"commit":"","source_request":""}` || req.BodyKind != "none" || req.BodyBytes != 0 || req.BodySHA256 != hex.EncodeToString(digest[:]) || req.ClientVersion != clientVersion {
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

func TestRunResourceSendsBodylessAction(t *testing.T) {
	response := `{"protocol":1,"request_id":"response","ok":true,"result":{"name":"db"}}`
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '"+response+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := SSHCommandPath
	SSHCommandPath = ssh
	t.Cleanup(func() { SSHCommandPath = oldPath })
	result, err := RunResource(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, "resource.remove", protocol.ResourceRemoveArgs{Name: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Raw) != response || result.Response.RequestID != "response" {
		t.Fatalf("result = %#v", result)
	}
}

func TestRunVersionCreateFakeSSHSuccess(t *testing.T) {
	repo := fakeVersionRepo(t)
	setupReceiveRepo(t)
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("SHIP_FAKE_SSH", "1")
	t.Setenv("SHIP_FAKE_COUNT", count)
	oldPath := SSHCommandPath
	SSHCommandPath = fakeSSHBinary(t)
	t.Cleanup(func() { SSHCommandPath = oldPath })
	oldInterval, oldDeadline := pollInterval, versionCreateDeadline
	pollInterval, versionCreateDeadline = time.Millisecond, 10*time.Second
	t.Cleanup(func() { pollInterval, versionCreateDeadline = oldInterval, oldDeadline })
	var out bytes.Buffer
	if err := RunVersionCreate(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, repo, "first", false, &out, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "building\npublishing\nversion: v_test\nimage: sha256:test\n") {
		t.Fatalf("output = %q", got)
	}
}

func TestRunDeployWithoutVersionCreatesThenDeploysOneJSONLine(t *testing.T) {
	repo := fakeVersionRepo(t)
	setupReceiveRepo(t)
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("SHIP_FAKE_SSH", "1")
	t.Setenv("SHIP_FAKE_DEPLOY", "1")
	t.Setenv("SHIP_FAKE_COUNT", count)
	oldPath := SSHCommandPath
	SSHCommandPath = fakeSSHBinary(t)
	t.Cleanup(func() { SSHCommandPath = oldPath })
	oldInterval, oldVersionDeadline, oldDeployDeadline := pollInterval, versionCreateDeadline, deployDeadline
	pollInterval, versionCreateDeadline, deployDeadline = time.Millisecond, 10*time.Second, 10*time.Second
	t.Cleanup(func() {
		pollInterval, versionCreateDeadline, deployDeadline = oldInterval, oldVersionDeadline, oldDeployDeadline
	})
	var out, errOut bytes.Buffer
	if err := RunDeploy(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, repo, "", "", true, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"deployment_id":"d_test"`) {
		t.Fatalf("JSON output = %q", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestRunRollbackUsesStandardPollingAndNamesRestoredDeployment(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "app.toml"), []byte("app = \"slice\"\nbox = \"box.example.com\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(t.TempDir(), "ssh")
	script := `#!/bin/sh
read header
case "$header" in
  *'"action":"rollback"'*) printf '%s\n' '{"protocol":1,"request_id":"r","ok":true,"result":{"operation":"op_rollback"}}' ;;
  *'"action":"operation.inspect"'*) printf '%s\n' '{"protocol":1,"request_id":"r","ok":true,"result":{"operation":"op_rollback","action":"rollback","stage":"watch","success":true,"version_id":"v_parent","deployment_id":"d_rollback","image_digest":"sha256:parent"}}' ;;
esac
`
	if err := os.WriteFile(ssh, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := SSHCommandPath
	SSHCommandPath = ssh
	t.Cleanup(func() { SSHCommandPath = oldPath })
	var out, errOut bytes.Buffer
	if err := RunRollback(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, repo, false, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "deployment: d_rollback") || !strings.Contains(out.String(), "version: v_parent") {
		t.Fatalf("rollback output = %q", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("rollback stderr = %q", errOut.String())
	}
}

func TestRunVersionCreateMissingManifestFailsBeforeSSH(t *testing.T) {
	repo := t.TempDir()
	called := filepath.Join(t.TempDir(), "called")
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nprintf called > \"$SHIP_FAKE_CALLED\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_FAKE_CALLED", called)
	oldPath := SSHCommandPath
	SSHCommandPath = ssh
	t.Cleanup(func() { SSHCommandPath = oldPath })
	var out bytes.Buffer
	err := RunVersionCreate(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, repo, "first", false, &out, &out)
	var manifestErr *ManifestError
	if !errors.As(err, &manifestErr) || !strings.Contains(err.Error(), "manifest: app.toml") {
		t.Fatalf("error = %T %v, want named manifest error", err, err)
	}
	if _, statErr := os.Stat(called); !os.IsNotExist(statErr) {
		t.Fatalf("ssh was called, marker stat error = %v", statErr)
	}
}

func TestRunVersionCreateInvalidManifestRendersValidationErrors(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "app.toml"), []byte("app = \"Bad\"\nunknown = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := RunVersionCreate(Config{}, repo, "first", false, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "manifest: app.toml: invalid configuration:") || !strings.Contains(err.Error(), "app: must be a lowercase slug") || !strings.Contains(err.Error(), "unknown: unknown field") {
		t.Fatalf("error = %v, want readable manifest validation errors", err)
	}
}

func TestRunVersionCreateFakeSSHFailureMapsTerminalError(t *testing.T) {
	repo := fakeVersionRepo(t)
	setupReceiveRepo(t)
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("SHIP_FAKE_SSH", "1")
	t.Setenv("SHIP_FAKE_COUNT", count)
	t.Setenv("SHIP_FAKE_FAIL", "1")
	t.Cleanup(func() { _ = os.Unsetenv("SHIP_FAKE_FAIL") })
	oldPath := SSHCommandPath
	SSHCommandPath = fakeSSHBinary(t)
	t.Cleanup(func() { SSHCommandPath = oldPath })
	oldInterval, oldDeadline := pollInterval, versionCreateDeadline
	pollInterval, versionCreateDeadline = time.Millisecond, 10*time.Second
	t.Cleanup(func() { pollInterval, versionCreateDeadline = oldInterval, oldDeadline })
	var out bytes.Buffer
	err := RunVersionCreate(Config{Target: "root@example", KnownHosts: "known_hosts", Identity: "identity"}, repo, "first", false, &out, &out)
	var rendered *AlreadyRenderedError
	if !errors.As(err, &rendered) {
		t.Fatalf("error = %T %v", err, err)
	}
	if !strings.Contains(out.String(), "build_failed: image build failed") || !strings.Contains(out.String(), "stage: publish") {
		t.Fatalf("failure output = %q", out.String())
	}
}

func fakeVersionRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "test@example"}, {"config", "user.name", "Test"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "app.toml"), []byte("app = \"slice\"\nbox = \"box.example.com\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = repo
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, output)
	}
	cmd = exec.Command("git", "commit", "-qm", "initial")
	cmd.Dir = repo
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	return repo
}

func setupReceiveRepo(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "box.git")
	cmd := exec.Command("git", "init", "--bare", "-q", bare)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, output)
	}
	t.Setenv("SHIP_TEST_RECEIVE_REPO", bare)
	return bare
}

func fakeSSHBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\nfor arg in \"$@\"; do\n  case \"$arg\" in\n    git-receive-pack*) exec git receive-pack \"$SHIP_TEST_RECEIVE_REPO\" ;;\n  esac\ndone\nexec \"$SHIP_TEST_BIN\" -test.run=TestFakeSSHProcess\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_TEST_BIN", os.Args[0])
	return path
}

func TestFakeSSHProcess(t *testing.T) {
	if os.Getenv("SHIP_FAKE_SSH") != "1" {
		return
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(2)
	}
	req, body, err := protocol.DecodeRequest(data)
	if err != nil {
		os.Exit(3)
	}
	if req.App != "slice" {
		os.Exit(5)
	}
	respond := func(result any) {
		_ = protocol.EncodeResponse(os.Stdout, protocol.NewResult(req.RequestID, result))
	}
	switch req.Action {
	case "version.create":
		if len(body) != 0 {
			os.Exit(4)
		}
		respond(protocol.VersionCreateResult{Operation: "op_test"})
	case "deploy":
		if os.Getenv("SHIP_FAKE_DEPLOY") != "1" {
			os.Exit(6)
		}
		respond(protocol.DeployResult{Operation: "op_deploy"})
	case "operation.inspect":
		inspectArgs := req.TypedArgs().(*protocol.OperationInspectArgs)
		if inspectArgs.Operation == "op_deploy" {
			respond(protocol.OperationInspectResult{Operation: "op_deploy", Action: "deploy", Stage: "watch", Success: boolPtr(true), VersionID: "v_test", DeploymentID: "d_test", ImageDigest: "sha256:test"})
			break
		}
		countPath := os.Getenv("SHIP_FAKE_COUNT")
		countBytes, _ := os.ReadFile(countPath)
		count, _ := strconv.Atoi(string(countBytes))
		_ = os.WriteFile(countPath, []byte(strconv.Itoa(count+1)), 0o600)
		if os.Getenv("SHIP_FAKE_FAIL") == "1" {
			respond(protocol.OperationInspectResult{Operation: "op_test", Action: "version.create", Stage: "publish", Success: boolPtr(false), Error: &protocol.Error{Code: "build_failed", Message: "image build failed"}})
		} else if count < 2 {
			respond(protocol.OperationInspectResult{Operation: "op_test", Action: "version.create", Active: true, Stage: "building"})
		} else {
			respond(protocol.OperationInspectResult{Operation: "op_test", Action: "version.create", Stage: "publishing", Success: boolPtr(true), VersionID: "v_test", ImageDigest: "sha256:test"})
		}
	}
	os.Exit(0)
}

func boolPtr(value bool) *bool { return &value }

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

func TestRemoteRefusalCollectsRemoteLines(t *testing.T) {
	if got := remoteRefusal("remote: first reason\nremote: second reason\nother\n"); got != "first reason; second reason" {
		t.Fatalf("remote refusal = %q", got)
	}
	if got := remoteRefusal("fatal: no remote explanation\n"); got != "" {
		t.Fatalf("remote refusal = %q, want empty", got)
	}
}

func TestShellQuoteAndSSHCommandLine(t *testing.T) {
	if got := shellQuote("a'b"); got != "'a'\\''b'" {
		t.Fatalf("shell quote = %q", got)
	}
	line := sshCommandLine(Config{KnownHosts: "known hosts", Identity: "id'file"})
	for _, want := range []string{"BatchMode=yes", "IdentitiesOnly=yes", "StrictHostKeyChecking=yes", "UserKnownHostsFile='known hosts'", "-i 'id'\\''file'"} {
		if !strings.Contains(line, want) {
			t.Fatalf("ssh command line %q missing %q", line, want)
		}
	}
}

func TestPushErrorFormatting(t *testing.T) {
	if got := (&PushError{Remote: "ref rejected", Cause: errors.New("exit status 1")}).Error(); got != "source push rejected: ref rejected" {
		t.Fatalf("remote push error = %q", got)
	}
	if got := (&PushError{Cause: errors.New("exit status 1")}).Error(); got != "source push failed: exit status 1" {
		t.Fatalf("local push error = %q", got)
	}
}
