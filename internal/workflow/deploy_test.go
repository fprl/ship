package workflow

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/edge"
	"ship/internal/protocol"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
)

func TestDeployOrdersReadinessBeforeCommitAndActivationAfterPointer(t *testing.T) {
	root, v, op := deployFixture(t, true)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\nedge = { admin_socket = \"/tmp/caddy.sock\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)

	var events []string
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		events = append(events, "create")
		return "candidate", nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error {
		if _, err := os.Stat(filepath.Join(root, "apps", "a_shop", "deployments", "d_2.json")); err == nil {
			t.Fatal("readiness ran after Deployment publication")
		}
		events = append(events, "ready")
		return nil
	}
	CompileProjection = func([]edge.AppInput) ([]byte, error) {
		events = append(events, "compile")
		return []byte(`{"ok":true}`), nil
	}
	ActivateProjection = func(string, []byte) error {
		current, err := records.ReadCurrent(root, "a_shop")
		if err != nil || current != "d_2" {
			events = append(events, "activate-before-current")
			return errors.New("current was not committed first")
		}
		events = append(events, "activate")
		return nil
	}
	WatchServing = func([]records.Route) error { events = append(events, "watch"); return nil }

	if err := RunDeploy(root, op); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(events, []string{"create", "ready", "compile", "activate", "watch"}) {
		t.Fatalf("events = %#v", events)
	}
	current, err := records.ReadCurrent(root, "a_shop")
	if err != nil || current != "d_2" {
		t.Fatalf("current = %q, %v", current, err)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || !result.Success || result.Payload.DeploymentID != "d_2" || result.Payload.VersionID != v.ID {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

func TestDeployCandidateFailureLeavesCurrentAndRemovesCandidateOnly(t *testing.T) {
	root, _, op := deployFixture(t, true)
	before, err := os.ReadFile(filepath.Join(root, "apps", "a_shop", "current"))
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { return "candidate", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return errors.New("unhealthy") }
	removed := ""
	RemoveExecution = func(name string) error { removed = name; return nil }

	if err := RunDeploy(root, op); err == nil {
		t.Fatal("unhealthy candidate was accepted")
	}
	after, err := os.ReadFile(filepath.Join(root, "apps", "a_shop", "current"))
	if err != nil || string(after) != string(before) || removed != "candidate" {
		t.Fatalf("current=%q before=%q removed=%q err=%v", after, before, removed, err)
	}
	if _, err := records.LoadDeployment(root, "a_shop", "d_2"); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("candidate failure wrote Deployment: %v", err)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || result.Success || result.Stage != "candidate" || result.Error == nil || result.Error.Code != "candidate_failed" || result.Payload.VersionID != op.Target {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

func TestDeployActivationFailureRollsBackToValidParent(t *testing.T) {
	root, v, op := deployFixture(t, true)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	exact := shipruntime.ManagedContainer{ID: "reused", Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": v.Processes[0].Name, "ship.spec": v.SpecDigest,
	}}
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{exact}, nil
	}
	created := false
	CreateProcessContainer = func(string, records.Version, string) (string, error) { created = true; return "created", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	activations := 0
	ActivateProjection = func(string, []byte) error {
		activations++
		if activations == 1 {
			return errors.New("caddy rejected projection")
		}
		return nil
	}

	if err := RunDeploy(root, op); err == nil {
		t.Fatal("activation failure was accepted")
	}
	if created {
		t.Fatal("exact-label reuse created a new container")
	}
	current, err := records.ReadCurrent(root, "a_shop")
	if err != nil || current != "d_3" {
		t.Fatalf("current = %q, %v", current, err)
	}
	rollback, err := records.LoadDeployment(root, "a_shop", "d_3")
	if err != nil {
		t.Fatal(err)
	}
	if rollback.Version != v.ID || rollback.Parent != "d_2" || rollback.Reason != "rollback" || rollback.TriggerOperationID != op.ID {
		t.Fatalf("rollback Deployment = %#v", rollback)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || result.Success || result.Stage != "edge" || result.Error == nil || result.Error.Code != "serves_error" || result.Payload.DeploymentID != "d_3" || result.Payload.VersionID != v.ID {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

func TestDeployActivationFailureWithoutParentKeepsCommittedSelection(t *testing.T) {
	root, v, op := deployFixture(t, false)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { return "candidate", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	activations := 0
	ActivateProjection = func(string, []byte) error {
		activations++
		return errors.New("caddy rejected projection")
	}

	if err := RunDeploy(root, op); err == nil {
		t.Fatal("activation failure was accepted")
	}
	if activations != 1 {
		t.Fatalf("activation attempts = %d, want one", activations)
	}
	current, err := records.ReadCurrent(root, "a_shop")
	if err != nil || current != "d_1" {
		t.Fatalf("current = %q, %v", current, err)
	}
	deployment, err := records.LoadDeployment(root, "a_shop", current)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Parent != "" {
		t.Fatalf("committed Deployment parent = %q, want empty", deployment.Parent)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || result.Success || result.Stage != "edge" || result.Error == nil || result.Error.Code != "serves_error" || result.Payload.DeploymentID != "d_1" || result.Payload.VersionID != v.ID {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

func TestRollbackReusesWarmParentAndPublishesFreshDeployment(t *testing.T) {
	root, v, deployOp := deployFixture(t, true)
	current := records.Deployment{Schema: 1, ID: "d_2", App: "a_shop", Version: v.ID, Parent: "d_1", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: v.CreatedAt, Reason: "deploy", TriggerOperationID: "op_current"}
	if err := records.CreateDeployment(root, current); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, "a_shop", current.ID); err != nil {
		t.Fatal(err)
	}
	op := rollbackOperation(t, root, deployOp)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	exact := shipruntime.ManagedContainer{ID: "warm-parent", Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": v.Processes[0].Name, "ship.spec": v.SpecDigest,
	}}
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{exact}, nil
	}
	created := 0
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		created++
		return "unexpected", nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }
	WatchServing = func([]records.Route) error { return nil }

	if err := RunRollback(root, op); err != nil {
		t.Fatal(err)
	}
	if created != 0 {
		t.Fatalf("warm parent created %d replacement containers", created)
	}
	d, err := records.LoadDeployment(root, "a_shop", "d_3")
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != v.ID || d.Parent != "d_2" || d.Reason != "rollback" || d.ID == "d_2" {
		t.Fatalf("rollback Deployment = %#v", d)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || !result.Success || result.Payload.VersionID != v.ID || result.Payload.DeploymentID != "d_3" {
		t.Fatalf("rollback result = %#v, %v", result, err)
	}
}

func TestRollbackWithoutCurrentOrParentRefusesBeforeRuntimeEffects(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withParent  bool
		wantCurrent string
	}{
		{name: "without current", withParent: false},
		{name: "without parent", withParent: true, wantCurrent: "d_1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, deployOp := deployFixture(t, tc.withParent)
			op := rollbackOperation(t, root, deployOp)
			old := saveWorkflowHooks()
			t.Cleanup(func() { restoreWorkflowHooks(old) })
			FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
				t.Fatal("runtime was observed before rollback refusal")
				return nil, nil
			}
			CreateProcessContainer = func(string, records.Version, string) (string, error) {
				t.Fatal("container was created before rollback refusal")
				return "", nil
			}

			if err := RunRollback(root, op); err == nil {
				t.Fatal("rollback without a parent was accepted")
			}
			if current, err := records.ReadCurrent(root, "a_shop"); tc.wantCurrent == "" {
				if !errors.Is(err, records.ErrNotFound) {
					t.Fatalf("current = %q, err=%v, want no current", current, err)
				}
			} else if err != nil || current != tc.wantCurrent {
				t.Fatalf("current = %q, err=%v, want %q", current, err, tc.wantCurrent)
			}
			if _, err := records.LoadDeployment(root, "a_shop", "d_2"); !errors.Is(err, records.ErrNotFound) {
				t.Fatalf("refusal wrote a Deployment: %v", err)
			}
			result, err := records.LoadOperationResult(root, op.ID)
			if err != nil || result.Success || result.Error == nil || result.Error.Code != "rollback_unavailable" {
				t.Fatalf("rollback refusal result = %#v, %v", result, err)
			}
		})
	}
}

func TestWatchServingRejects308Redirect(t *testing.T) {
	oldDeadline, oldEvery := watchDeadline, watchEvery
	watchDeadline, watchEvery = 2*time.Millisecond, time.Millisecond
	t.Cleanup(func() { watchDeadline, watchEvery = oldDeadline, oldEvery })
	calls := 0
	routes := []records.Route{{Host: "shop.box.example", Path: "/"}}
	err := watchServingWith(routes, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Host != "shop.box.example" || req.URL.String() != "http://127.0.0.1:80/" {
			t.Fatalf("watch request = host %q URL %q", req.Host, req.URL)
		}
		return &http.Response{StatusCode: http.StatusPermanentRedirect, Body: io.NopCloser(strings.NewReader("redirect")), Request: req}, nil
	})
	if err == nil || calls == 0 {
		t.Fatalf("308 was accepted, err=%v calls=%d", err, calls)
	}
}

func TestWatchServingRequiresEveryUniqueRoute(t *testing.T) {
	oldDeadline, oldEvery := watchDeadline, watchEvery
	watchDeadline, watchEvery = 2*time.Millisecond, time.Millisecond
	t.Cleanup(func() { watchDeadline, watchEvery = oldDeadline, oldEvery })
	routes := []records.Route{
		{Host: "shop.box.example", Path: "/"},
		{Host: "shop.box.example", Path: "/api"},
		{Host: "shop.box.example", Path: "/api"},
	}
	calls := map[string]int{}
	err := watchServingWith(routes, func(req *http.Request) (*http.Response, error) {
		calls[req.URL.Path]++
		if req.URL.Path != "/" || req.Host != "shop.box.example" {
			return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("failed")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
	})
	if err == nil || calls["/"] == 0 || calls["/api"] == 0 {
		t.Fatalf("failed second route was accepted, err=%v calls=%v", err, calls)
	}
}

type workflowHooks struct {
	create   func(string, records.Version, string) (string, error)
	port     func(string, int) (int, error)
	ready    func(records.Version, string, string, int) error
	image    func(string) bool
	remove   func(string) error
	stop     func(string) error
	inspect  func(string) bool
	find     func(string) ([]shipruntime.ManagedContainer, error)
	compile  func([]edge.AppInput) ([]byte, error)
	activate func(string, []byte) error
	watch    func([]records.Route) error
}

func saveWorkflowHooks() workflowHooks {
	h := workflowHooks{CreateProcessContainer, ObservedPort, ReadinessGate, ImageExists, RemoveExecution, StopExecution, InspectHealthy, FindManaged, CompileProjection, ActivateProjection, WatchServing}
	InspectHealthy = func(string) bool { return true }
	return h
}

func restoreWorkflowHooks(h workflowHooks) {
	CreateProcessContainer, ObservedPort, ReadinessGate, ImageExists, RemoveExecution, StopExecution, InspectHealthy, FindManaged, CompileProjection, ActivateProjection, WatchServing = h.create, h.port, h.ready, h.image, h.remove, h.stop, h.inspect, h.find, h.compile, h.activate, h.watch
}

func deployFixture(t *testing.T, withParent bool) (string, records.Version, records.OperationRequest) {
	t.Helper()
	root := t.TempDir()
	now := protocol.NewTimestamp(time.Date(2026, 8, 4, 12, 0, 0, 1, time.UTC))
	if err := records.CreateMember(root, records.Member{Schema: 1, ID: "m_alice", Name: "alice", Role: "owner", CreatedAt: now, PublicKeyFingerprints: []string{"SHA256:AA"}}); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: now, Creator: "m_alice", Sponsor: "m_alice"}); err != nil {
		t.Fatal(err)
	}
	v := records.Version{Schema: 1, ID: "v_2", App: "a_shop", CreatedAt: now, Actor: "m_alice", Sponsor: "m_alice", SourceCommit: strings.Repeat("a", 40), SourceRequest: strings.Repeat("a", 26), ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat("b", 64), Processes: []records.Process{{Name: "web", CommandForm: "none", Port: 8080}}, Routes: []records.Route{{Name: "web", Host: "shop.box.example", Path: "/", Process: "web"}}, Vars: map[string]string{}}
	var err error
	v.SpecDigest, err = records.VersionSpecDigest(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateVersion(root, v); err != nil {
		t.Fatal(err)
	}
	if withParent {
		parent := records.Deployment{Schema: 1, ID: "d_1", App: "a_shop", Version: v.ID, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: now, TriggerOperationID: "op_parent"}
		if err := records.CreateDeployment(root, parent); err != nil {
			t.Fatal(err)
		}
		if err := records.WriteCurrent(root, "a_shop", parent.ID); err != nil {
			t.Fatal(err)
		}
	}
	op := records.OperationRequest{Schema: 1, ID: "op_deploytest", Action: "deploy", App: "a_shop", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: now, Target: v.ID}
	if err := records.CreateOperationRequest(root, op); err != nil {
		t.Fatal(err)
	}
	return root, v, op
}

func rollbackOperation(t *testing.T, root string, base records.OperationRequest) records.OperationRequest {
	t.Helper()
	base.ID = "op_rollbacktest"
	base.Action = "rollback"
	base.Target = ""
	if err := records.CreateOperationRequest(root, base); err != nil {
		t.Fatal(err)
	}
	return base
}
