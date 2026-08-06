package workflow

import (
	"bytes"
	"errors"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/edge"
	"ship/internal/protocol"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
)

func TestMultiProcessDeployOrdersRoutesWorkersAndCommit(t *testing.T) {
	root, target, op, parent := multiDeployFixture(t)
	writeBoxConfig(t, "domain = \"box.example\"\n[retention]\nparents_for = \"1h\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	events := []string{}
	findCalls := 0
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		findCalls++
		if findCalls == 1 {
			return nil, nil
		}
		deadWorker := managedProcess(target, shipruntime.ContainerName(target, "worker"), "worker")
		deadWorker.Running = false
		return []shipruntime.ManagedContainer{
			managedProcess(parent, "parent-web", "web"), managedProcess(parent, "parent-api", "api"), managedProcess(parent, "parent-worker", "worker"),
			managedProcess(target, "target-web", "web"), managedProcess(target, "target-api", "api"), deadWorker,
		}, nil
	}
	CreateProcessContainer = func(_ string, v records.Version, process string) (string, error) {
		name := v.ID + "-" + process
		events = append(events, "create:"+process)
		return name, nil
	}
	ObservedPort = func(name string, _ int) (int, error) {
		if strings.Contains(name, "web") {
			return 18080, nil
		}
		return 18081, nil
	}
	ReadinessGate = func(_ records.Version, process, _ string, _ int) error {
		events = append(events, "ready:"+process)
		return nil
	}
	StopExecution = func(name string) error {
		events = append(events, "stop:"+name)
		return nil
	}
	RemoveExecution = func(name string) error {
		events = append(events, "remove:"+name)
		return nil
	}
	CompileProjection = func(inputs []edge.AppInput) ([]byte, error) {
		events = append(events, "compile")
		if len(inputs) != 1 || !reflect.DeepEqual(inputs[0].ProcessPorts, map[string]int{"web": 18080, "api": 18081}) {
			t.Fatalf("multi-route ports = %#v", inputs)
		}
		return []byte(`{"ok":true}`), nil
	}
	ActivateProjection = func(string, []byte) error { events = append(events, "edge"); return nil }
	WatchServing = func([]records.Route) error { events = append(events, "watch"); return nil }

	if err := RunDeploy(root, op); err != nil {
		t.Fatal(err)
	}
	want := []string{"create:api", "ready:api", "create:web", "ready:web", "stop:parent-worker", "compile", "edge", "remove:" + shipruntime.ContainerName(target, "worker"), "create:worker", "ready:worker", "watch"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
	current, err := records.ReadCurrent(root, target.App)
	if err != nil || current != "d_2" {
		t.Fatalf("current = %q, %v", current, err)
	}
}

func TestMultiProcessCandidateFailureRemovesOnlyFreshContainers(t *testing.T) {
	root, target, op, _ := multiDeployFixture(t)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	created := []string{}
	CreateProcessContainer = func(_ string, _ records.Version, process string) (string, error) {
		name := "fresh-" + process
		created = append(created, name)
		return name, nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(_ records.Version, process, _ string, _ int) error {
		if process == "api" {
			return errors.New("api unhealthy")
		}
		return nil
	}
	removed := []string{}
	RemoveExecution = func(name string) error { removed = append(removed, name); return nil }
	if err := RunDeploy(root, op); err == nil {
		t.Fatal("unhealthy routed candidate was accepted")
	}
	current, err := records.ReadCurrent(root, target.App)
	if err != nil || current != parentDeploymentID {
		t.Fatalf("current = %q, %v", current, err)
	}
	if !reflect.DeepEqual(removed, []string{"fresh-api"}) {
		t.Fatalf("removed = %#v", removed)
	}
	if _, err := records.LoadDeployment(root, target.App, "d_2"); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("candidate Deployment exists: %v", err)
	}
}

func TestMultiProcessWorkerFailureCommitsAndRollbackRecreatesParentWorker(t *testing.T) {
	root, target, deployOp, parent := multiDeployFixture(t)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	findCalls := 0
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		findCalls++
		switch findCalls {
		case 1:
			return nil, nil
		case 2:
			return []shipruntime.ManagedContainer{managedProcess(parent, "parent-worker", "worker")}, nil
		case 3:
			return []shipruntime.ManagedContainer{managedProcess(target, "target-web", "web"), managedProcess(target, "target-api", "api")}, nil
		default:
			return []shipruntime.ManagedContainer{managedProcess(target, "target-web", "web"), managedProcess(target, "target-api", "api")}, nil
		}
	}
	CreateProcessContainer = func(_ string, v records.Version, process string) (string, error) { return v.ID + "-" + process, nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(_ records.Version, process, _ string, _ int) error {
		if process == "worker" {
			return errors.New("worker unavailable")
		}
		return nil
	}
	stopped := []string{}
	StopExecution = func(name string) error {
		stopped = append(stopped, name)
		return nil
	}
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }
	WatchServing = func([]records.Route) error { return nil }
	if err := RunDeploy(root, deployOp); err != nil {
		t.Fatal(err)
	}
	result, err := records.LoadOperationResult(root, deployOp.ID)
	if err != nil || !result.Success || result.Stage != "selected_but_degraded" {
		t.Fatalf("worker-degraded result = %#v, %v", result, err)
	}
	if !reflect.DeepEqual(stopped, []string{"parent-worker"}) {
		t.Fatalf("deploy stopped = %#v", stopped)
	}
	if !strings.Contains(result.Stage, "degraded") {
		t.Fatalf("worker warning stage = %q", result.Stage)
	}

	rollback := deployOp
	rollback.ID = "op_multirollback"
	rollback.Action = "rollback"
	rollback.Target = ""
	if err := records.CreateOperationRequest(root, rollback); err != nil {
		t.Fatal(err)
	}
	findCalls = 0
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		findCalls++
		if findCalls == 1 {
			return []shipruntime.ManagedContainer{managedProcess(parent, "warm-web", "web"), managedProcess(parent, "warm-api", "api"), managedProcess(target, "child-worker", "worker")}, nil
		}
		return []shipruntime.ManagedContainer{managedProcess(parent, "warm-web", "web"), managedProcess(parent, "warm-api", "api"), managedProcess(target, "child-worker", "worker")}, nil
	}
	if err := RunRollback(root, rollback); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stopped, []string{"parent-worker", "child-worker"}) {
		t.Fatalf("deploy and rollback stopped = %#v", stopped)
	}
	rollbackResult, err := records.LoadOperationResult(root, rollback.ID)
	if err != nil || !rollbackResult.Success || rollbackResult.Payload.VersionID != parent.ID {
		t.Fatalf("rollback result = %#v, %v", rollbackResult, err)
	}
}

func TestMultiProcessReconcileEnsuresEveryProcessIndependently(t *testing.T) {
	root, target, _, _ := multiDeployFixture(t)
	current := records.Deployment{Schema: 1, ID: "d_2", App: target.App, Version: target.ID, Parent: parentDeploymentID, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: target.CreatedAt, TriggerOperationID: "op_current"}
	if err := records.CreateDeployment(root, current); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, target.App, current.ID); err != nil {
		t.Fatal(err)
	}
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	created := []string{}
	findCalls := 0
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		findCalls++
		if findCalls == 1 {
			return nil, nil
		}
		return []shipruntime.ManagedContainer{managedProcess(target, "v-2-web", "web"), managedProcess(target, "v-2-api", "api"), managedProcess(target, "v-2-worker", "worker")}, nil
	}
	CreateProcessContainer = func(_ string, _ records.Version, process string) (string, error) {
		created = append(created, process)
		return "v-2-" + process, nil
	}
	ImageExists = func(string) bool { return true }
	ObservedPort = func(_ string, port int) (int, error) {
		if port == 8080 {
			return 18080, nil
		}
		return 18081, nil
	}
	ReadinessGate = func(_ records.Version, process, _ string, _ int) error {
		if process == "api" || process == "worker" {
			return errors.New(process + " degraded")
		}
		return nil
	}
	CompileProjection = func(inputs []edge.AppInput) ([]byte, error) {
		if len(inputs) != 1 || !reflect.DeepEqual(inputs[0].ProcessPorts, map[string]int{"web": 18080, "api": 18081}) {
			t.Fatalf("reconcile route ports = %#v", inputs)
		}
		return []byte(`{"ok":true}`), nil
	}
	ActivateProjection = func(string, []byte) error { return nil }
	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(created, []string{"api", "web", "worker"}) {
		t.Fatalf("created processes = %#v", created)
	}
	for _, process := range []string{"api", "worker"} {
		if !strings.Contains(output.String(), "process="+process) {
			t.Fatalf("missing per-process degradation for %s: %q", process, output.String())
		}
	}
}

func TestEnsureProcessContainerRemovesExitedDeterministicNameBeforeCreate(t *testing.T) {
	v := records.Version{App: "a_shop", ID: "v_2", SpecDigest: "spec"}
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	events := []string{}
	RemoveExecution = func(name string) error { events = append(events, "remove:"+name); return nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		events = append(events, "create")
		return "new", nil
	}
	dead := shipruntime.ManagedContainer{ID: "dead", Name: shipruntime.ContainerName(v, "worker"), Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": "worker", "ship.spec": v.SpecDigest,
	}}
	name, fresh, err := ensureProcessContainer("", v, "worker", []shipruntime.ManagedContainer{dead})
	if err != nil || name != "new" || !fresh || !reflect.DeepEqual(events, []string{"remove:dead", "create"}) {
		t.Fatalf("ensure exited worker: name=%q fresh=%v events=%v err=%v", name, fresh, events, err)
	}
}

func TestEnsureProcessContainerReusesRunningExactMatch(t *testing.T) {
	v := records.Version{App: "a_shop", ID: "v_2", SpecDigest: "spec"}
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	removed, created := false, false
	RemoveExecution = func(string) error { removed = true; return nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		created = true
		return "new", nil
	}
	running := shipruntime.ManagedContainer{ID: "running", Name: shipruntime.ContainerName(v, "worker"), Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": "worker", "ship.spec": v.SpecDigest,
	}}
	name, fresh, err := ensureProcessContainer("", v, "worker", []shipruntime.ManagedContainer{running})
	if err != nil || name != "running" || fresh || removed || created {
		t.Fatalf("ensure running worker: name=%q fresh=%v removed=%v created=%v err=%v", name, fresh, removed, created, err)
	}
}

const parentDeploymentID = "d_1"

func multiDeployFixture(t *testing.T) (string, records.Version, records.OperationRequest, records.Version) {
	t.Helper()
	root := t.TempDir()
	now := protocol.NewTimestamp(time.Date(2026, 8, 5, 12, 0, 0, 1, time.UTC))
	if err := records.CreateMember(root, records.Member{Schema: 1, ID: "m_alice", Name: "alice", Role: "owner", CreatedAt: now, PublicKeyFingerprints: []string{"SHA256:AA"}}); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: now, Creator: "m_alice", Sponsor: "m_alice"}); err != nil {
		t.Fatal(err)
	}
	parent := multiVersion(t, root, "v_1", now, "a")
	target := multiVersion(t, root, "v_2", now, "b")
	parentDeployment := records.Deployment{Schema: 1, ID: parentDeploymentID, App: "a_shop", Version: parent.ID, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: now, TriggerOperationID: "op_parent"}
	if err := records.CreateDeployment(root, parentDeployment); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, "a_shop", parentDeployment.ID); err != nil {
		t.Fatal(err)
	}
	op := records.OperationRequest{Schema: 1, ID: "op_multideploy", Action: "deploy", App: "a_shop", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: now, Target: target.ID}
	if err := records.CreateOperationRequest(root, op); err != nil {
		t.Fatal(err)
	}
	return root, target, op, parent
}

func multiVersion(t *testing.T, root, id string, now protocol.Timestamp, marker string) records.Version {
	t.Helper()
	v := records.Version{Schema: 1, ID: id, App: "a_shop", CreatedAt: now, Actor: "m_alice", Sponsor: "m_alice", SourceCommit: strings.Repeat(marker, 40), SourceRequest: strings.Repeat("a", 26), ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat(marker, 64), Processes: []records.Process{
		{Name: "api", CommandForm: "none", Port: 8081},
		{Name: "web", CommandForm: "none", Port: 8080},
		{Name: "worker", CommandForm: "exec", Exec: []string{"worker"}, HealthcheckHTTP: `command:{"kind":"exec","args":["/health"]}`},
	}, Routes: []records.Route{
		{Name: "web", Host: "shop.box.example", Path: "/", Process: "web"},
		{Name: "api", Host: "shop.box.example", Path: "/api", Process: "api"},
	}, Vars: map[string]string{"MARKER": marker}}
	var err error
	v.SpecDigest, err = records.VersionSpecDigest(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateVersion(root, v); err != nil {
		t.Fatal(err)
	}
	return v
}

func managedProcess(v records.Version, id, process string) shipruntime.ManagedContainer {
	return shipruntime.ManagedContainer{ID: id, Name: id, Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": process, "ship.spec": v.SpecDigest,
	}}
}
