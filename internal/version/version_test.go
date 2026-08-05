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
	root, tree, pack := versionFixture(t, true, true)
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

	op1 := createVersionOperation(t, root, tree, pack)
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

	op2 := createVersionOperation(t, root, tree, nil)
	if err := RunOperation(op2); err != nil {
		t.Fatal(err)
	}
	if _, err := records.LoadVersion(root, "a_demo", "v_2"); err != nil {
		t.Fatalf("v2 was not published: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "source", "builds", op1)); !os.IsNotExist(err) {
		t.Fatalf("build directory remained for op1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "operations", op1, "staging.pack")); !os.IsNotExist(err) {
		t.Fatalf("staging remained for op1: %v", err)
	}
}

func TestRunOperationFlushFailurePreventsVersionPublication(t *testing.T) {
	root, tree, pack := versionFixture(t, true, true)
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

	op := createVersionOperation(t, root, tree, pack)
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

func TestRunOperationRefusesTreeWithWithheldObject(t *testing.T) {
	root := t.TempDir()
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "source", "objects")
	if err := os.MkdirAll(filepath.Dir(store), 0700); err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, "git", "init", "--bare", "--quiet", store)
	blob := strings.TrimSpace(string(runTestCommandInput(t, []byte("withheld\n"), "git", "--git-dir="+store, "hash-object", "-w", "--stdin")))
	tree := strings.TrimSpace(string(runTestCommandInput(t, []byte("100644 blob "+blob+"\tapp.toml\n"), "git", "--git-dir="+store, "mktree")))
	if err := os.Remove(filepath.Join(store, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	op := createVersionOperation(t, root, tree, nil)
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := RunOperation(op); err == nil {
		t.Fatal("withheld tree object was accepted")
	}
	result, err := records.LoadOperationResult(root, op)
	if err != nil || result.Success || result.Stage != "unpack" {
		t.Fatalf("withheld-object result = %#v, err=%v", result, err)
	}
}

func TestRunOperationWritesOneTerminalFailureAtEachStage(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		setup func(t *testing.T, root, tree string)
	}{
		{name: "unpack", stage: "unpack", setup: func(t *testing.T, root, tree string) {}},
		{name: "checkout", stage: "checkout", setup: func(t *testing.T, root, tree string) {}},
		{name: "manifest", stage: "manifest", setup: func(t *testing.T, root, tree string) {}},
		{name: "build", stage: "build", setup: func(t *testing.T, root, tree string) {}},
		{name: "resolve", stage: "resolve", setup: func(t *testing.T, root, tree string) {}},
		{name: "publish", stage: "publish", setup: func(t *testing.T, root, tree string) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, tree, pack := versionFixture(t, tc.name != "unpack" && tc.name != "manifest", tc.name != "resolve")
			config := filepath.Join(t.TempDir(), "box.toml")
			if err := os.WriteFile(config, []byte("domain = \"example.test\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SHIP_STORAGE_ROOT", root)
			t.Setenv("SHIP_BOX_CONFIG", config)
			tc.setup(t, root, tree)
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
				tree = strings.Repeat("a", 40)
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
			op := createVersionOperation(t, root, tree, pack)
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

func versionFixture(t *testing.T, includeApp, explicitPort bool) (root, tree string, pack []byte) {
	t.Helper()
	root = t.TempDir()
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "source", "objects")
	if err := os.MkdirAll(filepath.Dir(store), 0700); err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, "git", "init", "--bare", "--quiet", store)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	runTestCommand(t, "git", "-C", repo, "init", "--quiet")
	if includeApp {
		port := ""
		if explicitPort {
			port = "port = 8080\n"
		}
		writeTestFile(t, filepath.Join(repo, "app.toml"), "app = \"demo\"\nbox = \"proof\"\n[processes.web]\n"+port+"[vars]\nFOO = \"bar\"\n")
	}
	writeTestFile(t, filepath.Join(repo, "Dockerfile"), "FROM scratch\n")
	index := filepath.Join(t.TempDir(), "index")
	runTestCommandEnv(t, []string{"GIT_INDEX_FILE=" + index}, "git", "-C", repo, "read-tree", "--empty")
	var info bytes.Buffer
	for _, name := range []string{"app.toml", "Dockerfile"} {
		if !includeApp && name == "app.toml" {
			continue
		}
		oid := strings.TrimSpace(string(runTestCommand(t, "git", "-C", repo, "hash-object", "-w", filepath.Join(repo, name))))
		info.WriteString("100644 ")
		info.WriteString(oid)
		info.WriteString("\t")
		info.WriteString(name)
		info.WriteByte('\n')
	}
	runTestCommandEnvInput(t, []string{"GIT_INDEX_FILE=" + index}, info.Bytes(), "git", "-C", repo, "update-index", "--index-info")
	tree = strings.TrimSpace(string(runTestCommandEnv(t, []string{"GIT_INDEX_FILE=" + index}, "git", "-C", repo, "write-tree")))
	packCmd := exec.Command("git", "-C", repo, "pack-objects", "--stdout", "--revs")
	packCmd.Stdin = strings.NewReader(tree + "\n")
	var stderr bytes.Buffer
	packCmd.Stderr = &stderr
	pack, err := packCmd.Output()
	if err != nil {
		t.Fatalf("pack-objects: %v: %s", err, stderr.String())
	}
	return root, tree, pack
}

func createVersionOperation(t *testing.T, root, tree string, pack []byte) string {
	t.Helper()
	op, err := records.NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateOperationRequest(root, records.OperationRequest{Schema: 1, ID: op, Action: "version.create", App: "a_demo", Actor: "m_bootstrap", Sponsor: "m_bootstrap", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Tree: tree}); err != nil {
		t.Fatal(err)
	}
	if len(pack) != 0 {
		if err := os.WriteFile(filepath.Join(root, "operations", op, "staging.pack"), pack, 0600); err != nil {
			t.Fatal(err)
		}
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
