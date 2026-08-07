package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/client"
	"ship/internal/protocol"
)

func TestVersionCreateFailureRendering(t *testing.T) {
	cases := []struct {
		name string
		mode string
		code string
		json bool
	}{
		{name: "create human", mode: "create", code: "version_rejected"},
		{name: "create json", mode: "create", code: "version_rejected", json: true},
		{name: "poll human", mode: "poll", code: "build_failed"},
		{name: "poll json", mode: "poll", code: "build_failed", json: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeVersionRepo(t)
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(repo); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })
			ssh := fakeVersionFailureSSH(t)
			old := client.SSHCommandPath
			client.SSHCommandPath = ssh
			t.Cleanup(func() { client.SSHCommandPath = old })
			t.Setenv("SHIP_FAKE_FAILURE", tc.mode)
			t.Setenv("SHIP_TARGET", "root@example")
			t.Setenv("SHIP_KNOWN_HOSTS", "known_hosts")
			t.Setenv("SHIP_IDENTITY", "identity")
			setupReceiveRepo(t)

			var out, errOut bytes.Buffer
			args := []string{"version", "create"}
			if tc.json {
				args = append(args, "--json")
			}
			if code := run(args, bytes.NewReader(nil), &out, &errOut); code != 1 {
				t.Fatalf("exit code = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			if strings.Count(out.String()+errOut.String(), tc.code) != 1 {
				t.Fatalf("error code was not rendered exactly once, stdout = %q, stderr = %q", out.String(), errOut.String())
			}
			if tc.json {
				if !strings.HasSuffix(out.String(), "\n") || errOut.Len() != 0 {
					t.Fatalf("json rendering = stdout %q, stderr %q", out.String(), errOut.String())
				}
			} else if !strings.Contains(errOut.String(), tc.code) {
				t.Fatalf("human rendering = stdout %q, stderr %q", out.String(), errOut.String())
			}
		})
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

func setupReceiveRepo(t *testing.T) {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "box.git")
	cmd := exec.Command("git", "init", "--bare", "-q", bare)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, output)
	}
	t.Setenv("SHIP_TEST_RECEIVE_REPO", bare)
}

func fakeVersionFailureSSH(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    git-receive-pack*) exec git receive-pack "$SHIP_TEST_RECEIVE_REPO" ;;
  esac
done
read header
cat >/dev/null
case "$SHIP_FAKE_FAILURE:$header" in
  create:*version.create*) printf '%s\n' '{"protocol":1,"request_id":"r","ok":false,"error":{"code":"version_rejected","message":"version was rejected","details":{"action":"version.create"}}}' ;;
  poll:*version.create*) printf '%s\n' '{"protocol":1,"request_id":"r","ok":true,"result":{"operation":"op_test"}}' ;;
  poll:*operation.inspect*) printf '%s\n' '{"protocol":1,"request_id":"r","ok":true,"result":{"operation":"op_test","action":"version.create","stage":"publish","success":false,"error":{"code":"build_failed","message":"image build failed"}}}' ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunMapsUsageAndEnvelopeErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"app", "create", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 2 {
		t.Fatalf("missing connection settings exit code = %d, stderr = %q", code, errOut.String())
	}
	if errOut.Len() == 0 {
		t.Fatal("missing-settings usage error was not rendered")
	}

	path := fakeSSH(t, `{"protocol":1,"request_id":"r","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.inspect"}}}`)
	old := client.SSHCommandPath
	client.SSHCommandPath = path
	t.Cleanup(func() { client.SSHCommandPath = old })
	t.Setenv("SHIP_TARGET", "root@example")
	t.Setenv("SHIP_KNOWN_HOSTS", "known_hosts")
	t.Setenv("SHIP_IDENTITY", "identity")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"app", "inspect", "--json", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 1 {
		t.Fatalf("envelope exit code = %d, stderr = %q", code, errOut.String())
	}
	if want := `{"protocol":1,"request_id":"r","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.inspect"}}}` + "\n"; out.String() != want {
		t.Fatalf("json output = %q, want %q", out.String(), want)
	}
}

func TestRunResolvesConnectionFlagsFromEnvironment(t *testing.T) {
	path := fakeSSH(t, `{"protocol":1,"request_id":"r","ok":true,"result":{"action":"app.inspect","status":"ok"}}`)
	old := client.SSHCommandPath
	client.SSHCommandPath = path
	t.Cleanup(func() { client.SSHCommandPath = old })
	t.Setenv("SHIP_TARGET", "root@example")
	t.Setenv("SHIP_KNOWN_HOSTS", "known_hosts")
	t.Setenv("SHIP_IDENTITY", "identity")
	var out, errOut bytes.Buffer
	if code := run([]string{"app", "inspect", "--json", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 0 {
		t.Fatalf("environment-configured command exit code = %d, stderr = %q", code, errOut.String())
	}
	if out.Len() == 0 {
		t.Fatal("environment-configured command produced no output")
	}
}

func TestRenderExtendedAppInspectUsesTypedProjection(t *testing.T) {
	created := protocol.NewTimestamp(time.Date(2026, 8, 4, 12, 0, 0, 1, time.UTC))
	raw, _ := json.Marshal(protocol.AppInspectResult{AppRecordResult: protocol.AppRecordResult{ID: "a_demo", Name: "demo", CreatedAt: created, Creator: "m_owner", Sponsor: "m_owner"}, Current: protocol.AppInspectCurrent{Deployment: "d_2", Version: "v_3"}, Processes: []protocol.AppInspectProcess{{Name: "web", Container: "ctr", Running: true, Port: 18080}}, Route: protocol.AppInspectRoute{Host: "demo.box.example"}})
	result := client.Result{Response: protocol.Response{Protocol: protocol.Version, RequestID: "r", OK: true, Result: raw}}
	var out bytes.Buffer
	if err := render(&out, result, false, "app.inspect"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"current: deployment=d_2 version=v_3", "process: name=web container=ctr running=true port=18080", "route: host=demo.box.example"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("rendered inspect = %q, missing %q", out.String(), want)
		}
	}
}

func TestRenderHistoryTablesAreAlignedAndStable(t *testing.T) {
	ts := protocol.NewTimestamp(time.Date(2026, 8, 4, 12, 0, 0, 1, time.UTC))
	raw, _ := json.Marshal(protocol.VersionListResult{Versions: []protocol.VersionSummary{{ID: "v_1", CreatedAt: ts, Actor: "m_a", Message: "first", ImageDigest: "sha256:abc"}}})
	result := client.Result{Response: protocol.Response{Protocol: protocol.Version, RequestID: "r", OK: true, Result: raw}}
	var out bytes.Buffer
	if err := render(&out, result, false, "version.list"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "ID   CREATED AT") || !strings.Contains(got, "v_1") || !strings.Contains(got, "first") {
		t.Fatalf("version table = %q", got)
	}
	out.Reset()
	result.Response.Result, _ = json.Marshal(protocol.DeploymentListResult{Deployments: []protocol.DeploymentSummary{{ID: "d_2", Version: "v_2", Parent: "d_1", Actor: "m_a", CreatedAt: ts, Reason: "deploy", TriggerOperation: "op_x"}}})
	if err := render(&out, result, false, "deployment.list"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ID   VERSION") || !strings.Contains(out.String(), "d_2") {
		t.Fatalf("deployment table = %q", out.String())
	}
}

func TestResourceCommandInfoCoversAllVerbs(t *testing.T) {
	c := CLI{Resource: ResourceCommand{
		Create:  ResourceCreateCommand{Kind: "sqlite", Name: "db"},
		Inspect: ResourceInspectCommand{Name: "db"},
		Grant:   ResourceGrantCommand{Name: "db", App: "shop"},
		Revoke:  ResourceRevokeCommand{Name: "db", App: "shop"},
		Remove:  ResourceRemoveCommand{Name: "db"},
	}}
	cases := []struct {
		command string
		action  string
		args    any
	}{
		{"resource create", "resource.create", protocol.ResourceCreateArgs{Kind: "sqlite", Name: "db"}},
		{"resource list", "resource.list", protocol.ResourceListArgs{}},
		{"resource inspect", "resource.inspect", protocol.ResourceInspectArgs{Name: "db"}},
		{"resource grant", "resource.grant", protocol.ResourceGrantArgs{Name: "db", App: "shop"}},
		{"resource revoke", "resource.revoke", protocol.ResourceRevokeArgs{Name: "db", App: "shop"}},
		{"resource remove", "resource.remove", protocol.ResourceRemoveArgs{Name: "db"}},
	}
	for _, tc := range cases {
		action, app, args, jsonOutput := commandInfo(&c, tc.command)
		if action != tc.action || app != "" || jsonOutput || !reflect.DeepEqual(args, tc.args) {
			t.Fatalf("%s = %q, %q, %#v, %t", tc.command, action, app, args, jsonOutput)
		}
	}
}

func TestRenderResourceListAndInspect(t *testing.T) {
	result := gatewayWireResult(t, protocol.ResourceListResult{Resources: []protocol.ResourceResult{{ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_shop"}}}})
	var out bytes.Buffer
	if err := render(&out, result, false, "resource.list"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "ID    NAME") || !strings.Contains(got, "r_db") || !strings.Contains(got, "a_shop") {
		t.Fatalf("resource list = %q", got)
	}
	out.Reset()
	result = gatewayWireResult(t, protocol.ResourceResult{ID: "r_db", Name: "db", Kind: "sqlite", Policy: map[string]string{"z": "2", "a": "1"}, Grants: []string{"a_shop"}})
	if err := render(&out, result, false, "resource.inspect"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "kind: sqlite") || !strings.Contains(got, "policy: a=1\npolicy: z=2") || !strings.Contains(got, "grant: a_shop") {
		t.Fatalf("resource inspect = %q", got)
	}
}

func gatewayWireResult(t *testing.T, value any) client.Result {
	t.Helper()
	var wire bytes.Buffer
	if err := protocol.EncodeResponse(&wire, protocol.NewResult("r", value)); err != nil {
		t.Fatal(err)
	}
	response, err := protocol.DecodeResponse(bytes.TrimSpace(wire.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return client.Result{Response: response}
}

func fakeSSH(t *testing.T, response string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '" + response + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
