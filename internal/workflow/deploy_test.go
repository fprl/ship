package workflow

import (
	"errors"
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
	CreateProcessContainer = func(records.Version, string) (string, error) {
		events = append(events, "create")
		return "candidate", nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, int) error {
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
	WatchServing = func(string) error { events = append(events, "watch"); return nil }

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
	CreateProcessContainer = func(records.Version, string) (string, error) { return "candidate", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, int) error { return errors.New("unhealthy") }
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
	if err != nil || result.Success || result.Stage != "candidate" || result.Error == nil || result.Error.Code != "candidate_failed" || result.Payload.VersionID != op.Tree {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

func TestDeployActivationFailureLeavesNewCurrentAndSkipsCreationOnExactReuse(t *testing.T) {
	root, v, op := deployFixture(t, true)
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	exact := shipruntime.ManagedContainer{ID: "reused", Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": v.Process.Name, "ship.spec": v.SpecDigest,
	}}
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{exact}, nil
	}
	created := false
	CreateProcessContainer = func(records.Version, string) (string, error) { created = true; return "created", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return errors.New("caddy rejected projection") }

	if err := RunDeploy(root, op); err == nil {
		t.Fatal("activation failure was accepted")
	}
	if created {
		t.Fatal("exact-label reuse created a new container")
	}
	current, err := records.ReadCurrent(root, "a_shop")
	if err != nil || current != "d_2" {
		t.Fatalf("current = %q, %v", current, err)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || result.Success || result.Stage != "edge" || result.Error == nil || result.Error.Code != "serves_error" {
		t.Fatalf("result = %#v, %v", result, err)
	}
}

type workflowHooks struct {
	create   func(records.Version, string) (string, error)
	port     func(string, int) (int, error)
	ready    func(records.Version, string, int) error
	remove   func(string) error
	find     func(string) ([]shipruntime.ManagedContainer, error)
	compile  func([]edge.AppInput) ([]byte, error)
	activate func(string, []byte) error
	watch    func(string) error
}

func saveWorkflowHooks() workflowHooks {
	return workflowHooks{CreateProcessContainer, ObservedPort, ReadinessGate, RemoveExecution, FindManaged, CompileProjection, ActivateProjection, WatchServing}
}

func restoreWorkflowHooks(h workflowHooks) {
	CreateProcessContainer, ObservedPort, ReadinessGate, RemoveExecution, FindManaged, CompileProjection, ActivateProjection, WatchServing = h.create, h.port, h.ready, h.remove, h.find, h.compile, h.activate, h.watch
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
	v := records.Version{Schema: 1, ID: "v_2", App: "a_shop", CreatedAt: now, Actor: "m_alice", Sponsor: "m_alice", SourceTree: strings.Repeat("a", 40), ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat("b", 64), Process: records.Process{Name: "web", CommandForm: "none", Port: 8080}, Routes: []records.Route{{Name: "web", Host: "shop.box.example", Path: "/", Process: "web"}}, Vars: map[string]string{}}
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
	op := records.OperationRequest{Schema: 1, ID: "op_deploytest", Action: "deploy", App: "a_shop", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: now, Tree: v.ID}
	if err := records.CreateOperationRequest(root, op); err != nil {
		t.Fatal(err)
	}
	return root, v, op
}
