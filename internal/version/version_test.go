package version

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
)

func TestRunOperationPublishesV1ThenV2AndCleansBuild(t *testing.T) {
	root, commit := versionFixture(t, true, true)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"example.test\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_STORAGE_ROOT", root)
	t.Setenv("SHIP_BOX_CONFIG", config)
	oldPodman := PodmanRun
	oldSync := SyncRun
	t.Cleanup(func() { PodmanRun, SyncRun = oldPodman, oldSync })
	var calls []string
	PodmanRun = func(ctx context.Context, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "build" {
			calls = append(calls, "build")
			return []byte("sha256:" + strings.Repeat("1", 64) + "\n"), nil
		}
		t.Fatalf("unexpected Podman invocation: %#v", args)
		return nil, nil
	}
	SyncRun = func(ctx context.Context, args ...string) ([]byte, error) {
		calls = append(calls, "sync "+strings.Join(args, " "))
		return nil, nil
	}

	op1 := createVersionOperation(t, root, commit)
	if err := RunOperation(op1); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(calls, ","), "build,sync -f /var/lib/containers/storage"; got != want {
		t.Fatalf("runner order = %q, want %q", got, want)
	}
	v1, err := records.LoadVersion(root, "a_demo", "v_1")
	if err != nil || v1.ImageDigest != "sha256:"+strings.Repeat("1", 64) {
		t.Fatalf("v1 = %#v, err=%v", v1, err)
	}
	result1, err := records.LoadOperationResult(root, op1)
	if err != nil || !result1.Success || result1.Stage != "publish" || result1.Payload.VersionID != "v_1" {
		t.Fatalf("op1 result = %#v, err=%v", result1, err)
	}

	op2 := createVersionOperation(t, root, commit)
	if err := RunOperation(op2); err != nil {
		t.Fatal(err)
	}
	if _, err := records.LoadVersion(root, "a_demo", "v_2"); err != nil {
		t.Fatalf("v2 was not published: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "source", "builds", op1)); !os.IsNotExist(err) {
		t.Fatalf("build directory remained for op1: %v", err)
	}
}

func TestRunOperationFlushFailurePreventsVersionPublication(t *testing.T) {
	root, commit := versionFixture(t, true, true)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"example.test\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_STORAGE_ROOT", root)
	t.Setenv("SHIP_BOX_CONFIG", config)
	oldPodman, oldSync := PodmanRun, SyncRun
	t.Cleanup(func() { PodmanRun, SyncRun = oldPodman, oldSync })
	PodmanRun = func(context.Context, ...string) ([]byte, error) {
		return []byte("sha256:" + strings.Repeat("1", 64)), nil
	}
	var syncCalls [][]string
	SyncRun = func(_ context.Context, args ...string) ([]byte, error) {
		syncCalls = append(syncCalls, args)
		return nil, errors.New("sync failed")
	}

	op := createVersionOperation(t, root, commit)
	if err := RunOperation(op); err == nil || !strings.Contains(err.Error(), "container storage durability flush failed") {
		t.Fatalf("RunOperation error = %v", err)
	}
	result, err := records.LoadOperationResult(root, op)
	if err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Stage != "build" || result.Error == nil {
		t.Fatalf("flush failure result = %#v", result)
	}
	if len(syncCalls) != 2 || len(syncCalls[0]) != 2 || syncCalls[0][0] != "-f" || syncCalls[0][1] != "/var/lib/containers/storage" || len(syncCalls[1]) != 0 {
		t.Fatalf("sync calls = %#v", syncCalls)
	}
	if _, err := records.LoadVersion(root, "a_demo", "v_1"); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("published Version after flush failure: %v", err)
	}
}

func TestParseImageDigest(t *testing.T) {
	hex := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name   string
		output string
		want   string
	}{
		{name: "prefixed", output: "sha256:" + hex + "\n", want: "sha256:" + hex},
		{name: "bare", output: hex + "\n", want: "sha256:" + hex},
		{name: "malformed", output: "sha256:" + strings.Repeat("b", 63), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseImageDigest([]byte(tc.output))
			if tc.want == "" {
				if err == nil || err.Error() != "podman build did not return an immutable image digest" {
					t.Fatalf("parseImageDigest() error = %v", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseImageDigest() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestResolveProcessPortPerRoutedProcess(t *testing.T) {
	declared := 8080
	for _, tc := range []struct {
		name     string
		declared *int
		routed   bool
		exposed  []int
		want     int
		message  string
	}{
		{name: "declared", declared: &declared, routed: true, exposed: []int{9000, 9001}, want: 8080},
		{name: "single expose", routed: true, exposed: []int{9000}, want: 9000},
		{name: "worker never publishes", declared: &declared, routed: false, exposed: []int{9000}, want: 0},
		{name: "zero expose", routed: true, message: "declare processes.api.port or expose exactly one port"},
		{name: "multiple expose", routed: true, exposed: []int{9000, 9001}, message: "declare processes.api.port or expose exactly one port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveProcessPort("api", tc.declared, tc.routed, tc.exposed)
			if tc.message != "" {
				if err == nil || !strings.Contains(err.Error(), tc.message) {
					t.Fatalf("error = %v, want %q", err, tc.message)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("port = %d, err=%v, want %d", got, err, tc.want)
			}
		})
	}
}

func TestHealthcheckCommandIsCapturedInExecutionSpecString(t *testing.T) {
	got := healthcheck(&manifest.Healthcheck{Command: &manifest.Command{Kind: manifest.CommandExec, Args: []string{"/health", "--ready"}}})
	if !strings.HasPrefix(got, "command:") || !strings.Contains(got, `"kind":"exec"`) || !strings.Contains(got, `"/health"`) {
		t.Fatalf("encoded command healthcheck = %q", got)
	}
}

func TestCaptureVersionBindingsRecordsObservedResourceKind(t *testing.T) {
	root := t.TempDir()
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_demo"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	bindings, err := captureVersionBindings(root, "a_demo", map[string]string{"DATABASE": "db"})
	if err != nil || bindings["DATABASE"].Kind != "sqlite" {
		t.Fatalf("captured bindings = %#v, err=%v", bindings, err)
	}
	resource.Kind = "volume"
	if err := records.SaveResource(root, resource); err != nil {
		t.Fatal(err)
	}
	bindings, err = captureVersionBindings(root, "a_demo", map[string]string{"DATABASE": "db"})
	if err != nil || bindings["DATABASE"].Kind != "volume" {
		t.Fatalf("replacement bindings = %#v, err=%v", bindings, err)
	}
}

func TestEnsureAppRepoPublishesCompleteRepository(t *testing.T) {
	root := t.TempDir()
	repo, err := EnsureAppRepo(root, "a_demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range [][2]string{
		{"core.fsync", "objects,derived-metadata,reference"},
		{"core.fsyncMethod", "fsync"},
		{"receive.fsckObjects", "true"},
		{"receive.denyDeletes", "true"},
		{"receive.denyNonFastForwards", "true"},
		{"receive.maxInputSize", maxPushInputBytes},
	} {
		got, err := exec.Command("git", "--git-dir="+repo, "config", "--get", setting[0]).Output()
		if err != nil || strings.TrimSpace(string(got)) != setting[1] {
			t.Fatalf("config %s = %q, err=%v, want %q", setting[0], got, err, setting[1])
		}
	}
	hook, err := os.ReadFile(filepath.Join(repo, "hooks", "pre-receive"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(hook), "#!/bin/sh\nexec "+ShipBinaryPath+" _pre-receive\n"; got != want {
		t.Fatalf("pre-receive hook = %q, want %q", got, want)
	}
	assertNoTemporaryAppRepo(t, root)
}

func TestEnsureAppRepoCleansTemporaryRepositoryOnFailure(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	if _, err := EnsureAppRepo(root, "a_demo"); err == nil {
		t.Fatal("repository creation unexpectedly succeeded without git")
	}
	assertNoTemporaryAppRepo(t, root)
}

func TestEnsureAppRepoDoesNotReturnPartialRepository(t *testing.T) {
	root := t.TempDir()
	repo := AppRepo(root, "a_demo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAppRepo(root, "a_demo"); err == nil {
		t.Fatal("partial repository was returned")
	}
}

func TestInspectCommitContentUsesBoundCommit(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind error
		path string
	}{
		{name: "gitlink", kind: ErrSubmodule, path: "vendor/dep"},
		{name: "lfs", kind: ErrLFS, path: "asset.bin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, commit := contentFixture(t, tc.name)
			err := InspectCommitContent(repo, commit)
			var refusal *ContentRefusalError
			if !errors.As(err, &refusal) || !errors.Is(err, tc.kind) {
				t.Fatalf("error = %T %v, want %T", err, err, refusal)
			}
			if len(refusal.Paths) != 1 || refusal.Paths[0] != tc.path || refusal.Remaining != 0 {
				t.Fatalf("refusal = %#v, want path %q", refusal, tc.path)
			}
			if !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("error = %q, does not name %q", err, tc.path)
			}
		})
	}
}

func TestInspectCommitContentAllowsCleanAndUnmatchedLFSAttribute(t *testing.T) {
	for _, name := range []string{"clean", "unmatched-lfs"} {
		t.Run(name, func(t *testing.T) {
			repo, commit := contentFixture(t, name)
			if err := InspectCommitContent(repo, commit); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func contentFixture(t *testing.T, kind string) (string, string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	bare := filepath.Join(t.TempDir(), "app.git")
	runTestCommand(t, "git", "init", "--quiet", work)
	runTestCommand(t, "git", "-C", work, "config", "user.email", "test@example.invalid")
	runTestCommand(t, "git", "-C", work, "config", "user.name", "Ship Test")
	writeTestFile(t, filepath.Join(work, "tracked.txt"), "content\n")
	runTestCommand(t, "git", "-C", work, "add", "tracked.txt")
	runTestCommand(t, "git", "-C", work, "commit", "--quiet", "-m", "base")

	switch kind {
	case "gitlink":
		base := strings.TrimSpace(string(runTestCommand(t, "git", "-C", work, "rev-parse", "HEAD")))
		runTestCommand(t, "git", "-C", work, "update-index", "--add", "--cacheinfo", "160000,"+base+",vendor/dep")
		runTestCommand(t, "git", "-C", work, "commit", "--quiet", "-m", "gitlink")
	case "lfs":
		writeTestFile(t, filepath.Join(work, ".gitattributes"), "*.bin filter=lfs diff=lfs merge=lfs -text\n")
		writeTestFile(t, filepath.Join(work, "asset.bin"), "binary fixture\n")
		runTestCommand(t, "git", "-C", work, "add", ".gitattributes")
		blob := strings.TrimSpace(string(runTestCommand(t, "git", "-C", work, "hash-object", "--no-filters", "-w", "asset.bin")))
		runTestCommand(t, "git", "-C", work, "update-index", "--add", "--cacheinfo", "100644,"+blob+",asset.bin")
		tree := strings.TrimSpace(string(runTestCommand(t, "git", "-C", work, "write-tree")))
		parent := strings.TrimSpace(string(runTestCommand(t, "git", "-C", work, "rev-parse", "HEAD")))
		commit := strings.TrimSpace(string(runTestCommand(t, "git", "-C", work, "commit-tree", tree, "-p", parent, "-m", "lfs")))
		runTestCommand(t, "git", "-C", work, "update-ref", "HEAD", commit)
	case "unmatched-lfs":
		writeTestFile(t, filepath.Join(work, ".gitattributes"), "*.bin filter=lfs diff=lfs merge=lfs -text\n")
		runTestCommand(t, "git", "-C", work, "add", ".gitattributes")
		runTestCommand(t, "git", "-C", work, "commit", "--quiet", "-m", "unmatched lfs rule")
	case "clean":
	default:
		t.Fatalf("unknown fixture kind %q", kind)
	}

	runTestCommand(t, "git", "init", "--bare", "--quiet", bare)
	runTestCommand(t, "git", "-C", work, "push", "--quiet", bare, "HEAD:refs/heads/main")
	commit := strings.TrimSpace(string(runTestCommand(t, "git", "--git-dir="+bare, "rev-parse", "refs/heads/main")))
	return bare, commit
}

func assertNoTemporaryAppRepo(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "source", "repos"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".a_demo.tmp-") {
			t.Fatalf("temporary App repository remained: %s", entry.Name())
		}
	}
}

func TestRouteHostGrantBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		host    string
		wantErr bool
	}{
		{name: "foreign", host: "outside.example.net", wantErr: true},
		{name: "app host", host: "demo.example.test"},
		{name: "subdomain", host: "www.demo.example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRouteHostGrant([]string{tc.host}, "demo", "example.test")
			if tc.wantErr {
				var refused *RouteHostNotGrantedError
				if !errors.As(err, &refused) || !strings.Contains(err.Error(), tc.host) {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRunOperationWritesOneTerminalFailureAtEachStage(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		setup func(t *testing.T, root, commit string)
	}{
		{name: "unpack", stage: "unpack", setup: func(t *testing.T, root, commit string) {}},
		{name: "checkout", stage: "checkout", setup: func(t *testing.T, root, commit string) {}},
		{name: "manifest", stage: "manifest", setup: func(t *testing.T, root, commit string) {}},
		{name: "build", stage: "build", setup: func(t *testing.T, root, commit string) {}},
		{name: "resolve", stage: "resolve", setup: func(t *testing.T, root, commit string) {}},
		{name: "publish", stage: "publish", setup: func(t *testing.T, root, commit string) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, commit := versionFixture(t, tc.name != "unpack" && tc.name != "manifest", tc.name != "resolve")
			config := filepath.Join(t.TempDir(), "box.toml")
			if err := os.WriteFile(config, []byte("domain = \"example.test\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SHIP_STORAGE_ROOT", root)
			t.Setenv("SHIP_BOX_CONFIG", config)
			tc.setup(t, root, commit)
			oldGit, oldPodman := GitRun, PodmanRun
			t.Cleanup(func() { GitRun, PodmanRun = oldGit, oldPodman })
			GitRun = defaultGitRun
			PodmanRun = func(ctx context.Context, args ...string) ([]byte, error) {
				if len(args) > 0 && args[0] == "build" {
					return []byte("sha256:" + strings.Repeat("2", 64)), nil
				}
				return nil, errors.New("not expected")
			}
			switch tc.stage {
			case "unpack":
				commit = strings.Repeat("a", 40)
			case "checkout":
				old := GitRun
				GitRun = func(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
					if len(args) > 0 && args[0] == "read-tree" {
						return nil, errors.New("checkout failure")
					}
					return old(ctx, dir, env, stdin, args...)
				}
			case "build":
				PodmanRun = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("build failure") }
			case "resolve":
				_ = os.WriteFile(config, []byte("domain = \"example.test\"\n"), 0600)
			case "publish":
				// The App is removed by the fake builder after checkout.
				PodmanRun = func(context.Context, ...string) ([]byte, error) {
					_ = os.RemoveAll(filepath.Join(root, "apps", "a_demo"))
					return []byte("sha256:" + strings.Repeat("2", 64)), nil
				}
			}
			op := createVersionOperation(t, root, commit)
			if err := RunOperation(op); err == nil {
				t.Fatal("failure operation returned nil")
			}
			result, err := records.LoadOperationResult(root, op)
			if err != nil {
				t.Fatal(err)
			}
			if result.Success || result.Stage != tc.stage || result.Error == nil {
				t.Fatalf("terminal result = %#v", result)
			}
			if err := records.WriteOperationResult(root, result); !errors.Is(err, records.ErrAlreadyExists) {
				t.Fatalf("second terminal result error = %v", err)
			}
		})
	}
}

func versionFixture(t *testing.T, includeApp, explicitPort bool) (root, commit string) {
	t.Helper()
	root = t.TempDir()
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	store, err := EnsureAppRepo(root, "a_demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store, "hooks", "pre-receive")); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, "git", "-C", repo, "init", "--quiet")
	runTestCommand(t, "git", "-C", repo, "config", "user.email", "test@example.invalid")
	runTestCommand(t, "git", "-C", repo, "config", "user.name", "Ship Test")
	if includeApp {
		port := ""
		if explicitPort {
			port = "port = 8080\n"
		}
		writeTestFile(t, filepath.Join(repo, "app.toml"), "app = \"demo\"\nbox = \"proof\"\n[processes.web]\n"+port+"[vars]\nFOO = \"bar\"\n")
	}
	writeTestFile(t, filepath.Join(repo, "Dockerfile"), "FROM scratch\n")
	runTestCommand(t, "git", "-C", repo, "add", ".")
	runTestCommand(t, "git", "-C", repo, "commit", "--quiet", "-m", "fixture")
	commit = strings.TrimSpace(string(runTestCommand(t, "git", "-C", repo, "rev-parse", "HEAD")))
	request := strings.Repeat("a", 26)
	runTestCommand(t, "git", "-C", repo, "push", store, "HEAD:refs/ship/upload/"+request)
	writeTestFile(t, filepath.Join(store, "hooks", "pre-receive"), "#!/bin/sh\nexec "+ShipBinaryPath+" _pre-receive\n")
	if err := os.Chmod(filepath.Join(store, "hooks", "pre-receive"), 0700); err != nil {
		t.Fatal(err)
	}
	return root, commit
}

func createVersionOperation(t *testing.T, root, commit string) string {
	t.Helper()
	op, err := records.NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateOperationRequest(root, records.OperationRequest{Schema: 1, ID: op, Action: "version.create", App: "a_demo", Actor: "m_bootstrap", Sponsor: "m_bootstrap", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Commit: commit, SourceRequest: strings.Repeat("a", 26)}); err != nil {
		t.Fatal(err)
	}
	return op
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func runTestCommand(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	return runTestCommandEnv(t, nil, name, args...)
}

func runTestCommandInput(t *testing.T, input []byte, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = os.Environ()
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return out
}

func runTestCommandEnv(t *testing.T, env []string, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return out
}

func runTestCommandEnvInput(t *testing.T, env []string, input []byte, name string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return out
}
