package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/records"
)

func TestCreateProcessContainerAssemblesPodmanArgv(t *testing.T) {
	var calls [][]string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if args[0] == "create" {
			return []byte("cid\n"), nil
		}
		return nil, nil
	}
	v := testVersion("shell")
	v.Vars = map[string]string{"Z_LAST": "3", "A_FIRST": "1", "MIDDLE": "2"}
	v.Processes[0].Limits = &records.ProcessLimits{Memory: "256m", CPU: 1.5}
	got, err := CreateProcessContainer("", v, "web")
	if err != nil || got != "cid" {
		t.Fatalf("create = %q, %v", got, err)
	}
	want := []string{"create", "--name", "ship-a_slice-v_3-web", "--label", "ship.managed=true", "--label", "ship.app=a_slice", "--label", "ship.version=v_3", "--label", "ship.process=web", "--label", "ship.spec=spec", "--env", "A_FIRST=1", "--env", "MIDDLE=2", "--env", "Z_LAST=3", "--userns=auto", "--memory", "256m", "--cpus", "1.5", "-p", "127.0.0.1::8080", "--restart", "always", "sha256:" + strings.Repeat("a", 64), "/bin/sh", "-c", "exec app"}
	if !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("argv = %#v\nwant %#v", calls[0], want)
	}
	if !reflect.DeepEqual(calls[1], []string{"start", "cid"}) {
		t.Fatalf("start argv = %#v", calls[1])
	}
}

func TestCreateCommandForms(t *testing.T) {
	for _, form := range []string{"none", "exec"} {
		t.Run(form, func(t *testing.T) {
			var got []string
			old := PodmanRun
			t.Cleanup(func() { PodmanRun = old })
			PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
				if args[0] == "create" {
					got = args
					return []byte("id"), nil
				}
				return nil, nil
			}
			v := testVersion(form)
			if _, err := CreateProcessContainer("", v, "web"); err != nil {
				t.Fatal(err)
			}
			if form == "none" && contains(got, "--") {
				t.Fatalf("none command had override: %#v", got)
			}
			if form == "exec" && !reflect.DeepEqual(got[len(got)-3:], []string{"/usr/bin/app", "--serve", "web"}) {
				t.Fatalf("exec command = %#v", got)
			}
		})
	}
}

func TestObservedPortAndFindManaged(t *testing.T) {
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "port" {
			return []byte("8080/tcp -> 127.0.0.1:49152\n"), nil
		}
		return []byte(`[{"Id":"abc","Names":["ship-a"],"Labels":{"ship.managed":"true","ship.app":"a_slice"},"State":"running"}]`), nil
	}
	port, err := ObservedPort("abc", 8080)
	if err != nil || port != 49152 {
		t.Fatalf("port = %d, %v", port, err)
	}
	containers, err := FindManaged("a_slice")
	if err != nil || len(containers) != 1 || !containers[0].Running || containers[0].Name != "ship-a" {
		t.Fatalf("containers = %#v, %v", containers, err)
	}
}

func TestFindManagedClassifiesResourceRemovalStatesFailClosed(t *testing.T) {
	input := []byte(`[
		{"Id":"created","State":"created"},
		{"Id":"paused","State":"paused"},
		{"Id":"exited","State":"exited"},
		{"Id":"unknown","State":"mystery"}
	]`)
	containers, err := parseContainers(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(containers) != 4 {
		t.Fatalf("containers = %#v", containers)
	}
	for _, container := range containers {
		wantTerminal := container.ID == "exited"
		if container.Terminal != wantTerminal {
			t.Fatalf("container %s terminal = %v, want %v", container.ID, container.Terminal, wantTerminal)
		}
	}
}

func TestReadinessGateHTTPAndTimeout(t *testing.T) {
	oldTimeout, oldEvery := readinessTimeout, readinessEvery
	t.Cleanup(func() { readinessTimeout, readinessEvery = oldTimeout, oldEvery })
	readinessTimeout, readinessEvery = 40*time.Millisecond, 5*time.Millisecond
	for _, status := range []int{204, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
			defer s.Close()
			port := strings.Split(s.URL, ":")
			var p int
			_, _ = fmt.Sscanf(port[len(port)-1], "%d", &p)
			v := testVersion("none")
			v.Processes[0].HealthcheckHTTP = "/"
			err := ReadinessGate(v, "web", "cid", p)
			if status == 204 && err != nil {
				t.Fatal(err)
			}
			if status == 500 {
				var unhealthy *UnhealthyError
				if !errors.As(err, &unhealthy) {
					t.Fatalf("error = %v", err)
				}
			}
		})
	}
}

func TestReadinessGateCommandHealthcheckUsesContainerExecForms(t *testing.T) {
	oldTimeout, oldEvery := readinessTimeout, readinessEvery
	t.Cleanup(func() { readinessTimeout, readinessEvery = oldTimeout, oldEvery })
	readinessTimeout, readinessEvery = 40*time.Millisecond, 5*time.Millisecond
	for _, tc := range []struct {
		name string
		raw  string
		want []string
	}{
		{name: "shell", raw: `command:{"kind":"shell","shell":"test -f /ready"}`, want: []string{"exec", "cid", "/bin/sh", "-c", "test -f /ready"}},
		{name: "argv", raw: `command:{"kind":"exec","args":["/health", "--ready"]}`, want: []string{"exec", "cid", "/health", "--ready"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			old := PodmanRun
			t.Cleanup(func() { PodmanRun = old })
			PodmanRun = func(ctx context.Context, args ...string) ([]byte, error) {
				if ctx.Err() != nil {
					t.Fatalf("command healthcheck context was already expired: %v", ctx.Err())
				}
				calls = append(calls, append([]string(nil), args...))
				return nil, nil
			}
			v := testVersion("none")
			v.Processes[0].HealthcheckHTTP = tc.raw
			if err := ReadinessGate(v, "web", "cid", 0); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || !reflect.DeepEqual(calls[0], tc.want) {
				t.Fatalf("podman exec = %#v, want %#v", calls, tc.want)
			}
		})
	}
}

func TestRemoveExecution(t *testing.T) {
	var calls [][]string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) { calls = append(calls, args); return nil, nil }
	if err := RemoveExecution("candidate"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, [][]string{{"rm", "--force", "--time=10", "candidate"}}) {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestStopExecution(t *testing.T) {
	var calls [][]string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		return nil, nil
	}
	if err := StopExecution("worker"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, [][]string{{"stop", "--time=10", "worker"}}) {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestInspectHealthyReportsInspectFailure(t *testing.T) {
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "inspect" && args[1] == "broken" {
			return nil, errors.New("corrupt overlay")
		}
		return []byte("{}"), nil
	}
	if InspectHealthy("broken") {
		t.Fatal("broken container reported healthy")
	}
	if !InspectHealthy("healthy") {
		t.Fatal("healthy container reported broken")
	}
}

func TestImageExistsUsesPodmanImageExists(t *testing.T) {
	var calls [][]string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if args[2] == "sha256:"+strings.Repeat("b", 64) {
			return nil, errors.New("image not known")
		}
		return nil, nil
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if !ImageExists(digest) || ImageExists(strings.Repeat("b", 64)) || ImageExists("") {
		t.Fatal("ImageExists returned the wrong result")
	}
	if !reflect.DeepEqual(calls, [][]string{{"image", "exists", digest}, {"image", "exists", "sha256:" + strings.Repeat("b", 64)}}) {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestNormalizeImageDigest(t *testing.T) {
	valid := strings.Repeat("A", 64)
	for _, input := range []string{valid, "sha256:" + valid} {
		got, err := NormalizeImageDigest(input)
		if err != nil || got != "sha256:"+strings.Repeat("a", 64) {
			t.Errorf("NormalizeImageDigest(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "sha256:", strings.Repeat("a", 63), strings.Repeat("a", 65), "md5:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("g", 64)} {
		if _, err := NormalizeImageDigest(input); !errors.Is(err, ErrInvalidImageDigest) {
			t.Errorf("NormalizeImageDigest(%q) error = %v, want ErrInvalidImageDigest", input, err)
		}
	}
}

func TestCreateProcessContainerNormalizesBareImageID(t *testing.T) {
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	var createArgs []string
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "create" {
			createArgs = append([]string(nil), args...)
			return []byte("cid"), nil
		}
		return nil, nil
	}
	v := testVersion("none")
	v.ImageDigest = strings.Repeat("c", 64)
	if _, err := CreateProcessContainer("", v, "web"); err != nil {
		t.Fatal(err)
	}
	if createArgs[len(createArgs)-1] != "sha256:"+strings.Repeat("c", 64) {
		t.Fatalf("create image = %q", createArgs[len(createArgs)-1])
	}
}

func testVersion(form string) records.Version {
	v := records.Version{ID: "v_3", App: "a_slice", ImageDigest: "sha256:" + strings.Repeat("a", 64), SpecDigest: "spec", Processes: []records.Process{{Name: "web", Port: 8080, CommandForm: form, Shell: "exec app"}}}
	if form == "exec" {
		v.Processes[0].Shell = ""
		v.Processes[0].Exec = []string{"/usr/bin/app", "--serve", "web"}
	}
	return v
}

func TestCreateProcessContainerSelectsNamedProcess(t *testing.T) {
	var creates [][]string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "create" {
			creates = append(creates, append([]string(nil), args...))
			return []byte("cid"), nil
		}
		return nil, nil
	}
	v := testVersion("none")
	v.Vars = map[string]string{"TOKEN_MODE": "test", "Z_LAST": "3"}
	v.Processes = append(v.Processes, records.Process{Name: "worker", CommandForm: "exec", Exec: []string{"worker"}, Limits: &records.ProcessLimits{Memory: "128m", CPU: 0.5}})
	if _, err := CreateProcessContainer("", v, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateProcessContainer("", v, "worker"); err != nil {
		t.Fatal(err)
	}
	if len(creates) != 2 || !contains(creates[0], "ship.process=web") || !contains(creates[1], "ship.process=worker") || !contains(creates[1], "--env") || !contains(creates[1], "TOKEN_MODE=test") || !contains(creates[1], "--memory") || !contains(creates[1], "128m") || !contains(creates[1], "--cpus") || !contains(creates[1], "0.5") || contains(creates[1], "-p") {
		t.Fatalf("process selections = %#v", creates)
	}
	if _, err := CreateProcessContainer("", v, "missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing process error = %v", err)
	}
}

func TestCreateProcessContainerProjectsGrantedResources(t *testing.T) {
	root := t.TempDir()
	for _, resource := range []records.Resource{
		{Schema: 1, ID: "r_files", Name: "files", Kind: "volume", Grants: []string{"a_slice"}},
		{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_slice"}},
	} {
		if err := records.CreateResource(root, resource); err != nil {
			t.Fatal(err)
		}
	}
	v := testVersion("none")
	v.Bindings = map[string]records.VersionBinding{
		"FILES": {Resource: "files", Kind: "volume"}, "DATABASE": {Resource: "db", Kind: "sqlite"},
	}
	var createArgs []string
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "create" {
			createArgs = append([]string(nil), args...)
			return []byte("cid"), nil
		}
		return nil, nil
	}
	if _, err := CreateProcessContainer(root, v, "web"); err != nil {
		t.Fatal(err)
	}
	wantMounts := []string{
		"type=bind,src=" + filepath.Join(root, "resources", "r_db", "data") + ",dst=/resources/DATABASE,idmap",
		"type=bind,src=" + filepath.Join(root, "resources", "r_files", "data") + ",dst=/resources/FILES,idmap",
	}
	for _, mount := range wantMounts {
		if !contains(createArgs, mount) {
			t.Fatalf("mount %q missing from argv %#v", mount, createArgs)
		}
	}
	for _, env := range []string{"DATABASE=/resources/DATABASE/database.sqlite", "FILES=/resources/FILES"} {
		if !contains(createArgs, env) {
			t.Fatalf("environment %q missing from argv %#v", env, createArgs)
		}
	}
	if !contains(createArgs, "--userns=auto") {
		t.Fatalf("user namespace option missing from argv %#v", createArgs)
	}
	for i := 0; i+1 < len(createArgs); i++ {
		if createArgs[i] == "--label" && !strings.HasPrefix(createArgs[i+1], "ship.") {
			t.Fatalf("non-identity label carried into argv: %#v", createArgs)
		}
	}
	if !reflect.DeepEqual(createArgs[len(createArgs)-1:], []string{"sha256:" + strings.Repeat("a", 64)}) {
		t.Fatalf("image placement changed unexpectedly: %#v", createArgs)
	}
}

func TestCreateProcessContainerRefusesRevokedBindingBeforePodman(t *testing.T) {
	root := t.TempDir()
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_slice"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	resource.Grants = nil
	if err := records.SaveResource(root, resource); err != nil {
		t.Fatal(err)
	}
	v := testVersion("none")
	v.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}
	calls := 0
	old := PodmanRun
	t.Cleanup(func() { PodmanRun = old })
	PodmanRun = func(_ context.Context, _ ...string) ([]byte, error) {
		calls++
		return []byte("unexpected"), nil
	}
	_, err := CreateProcessContainer(root, v, "web")
	if !errors.Is(err, ErrResourceGrantRevoked) || !strings.Contains(err.Error(), `binding "DATABASE"`) || !strings.Contains(err.Error(), `Resource "db"`) {
		t.Fatalf("revoked grant error = %v", err)
	}
	if calls != 0 {
		t.Fatalf("Podman called after revoked grant: %d", calls)
	}
}

func TestKindSwapChangesSpecDigestAndRefusesStartBeforePodman(t *testing.T) {
	root := t.TempDir()
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_slice"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	v := testVersion("none")
	v.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}
	oldDigest, err := records.VersionSpecDigest(v)
	if err != nil {
		t.Fatal(err)
	}
	replacement := v
	replacement.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "volume"}}
	newDigest, err := records.VersionSpecDigest(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if oldDigest == newDigest {
		t.Fatalf("kind swap did not change execution-spec digest: %q", oldDigest)
	}

	resource.Kind = "volume"
	if err := records.SaveResource(root, resource); err != nil {
		t.Fatal(err)
	}
	calls := 0
	oldPodman := PodmanRun
	t.Cleanup(func() { PodmanRun = oldPodman })
	PodmanRun = func(_ context.Context, _ ...string) ([]byte, error) {
		calls++
		return nil, nil
	}
	_, err = CreateProcessContainer(root, v, "web")
	if !errors.Is(err, ErrResourceKindChanged) || !strings.Contains(err.Error(), `Resource "db"`) || !strings.Contains(err.Error(), "captured") {
		t.Fatalf("kind-swapped start error = %v", err)
	}
	if calls != 0 {
		t.Fatalf("Podman called after kind-swapped binding refusal: %d", calls)
	}
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
