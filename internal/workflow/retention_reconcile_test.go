package workflow

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/edge"
	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
	"ship/internal/version"
)

func TestEnforceRetentionKeepsCurrentAndWarmParentAndRemovesOlderExecution(t *testing.T) {
	root, v2, _ := deployFixture(t, false)
	v1 := testVersion(t, root, "v_1", "sha256:"+strings.Repeat("1", 64))
	v3 := testVersion(t, root, "v_3", "sha256:"+strings.Repeat("3", 64))
	d1 := testDeployment(t, root, "d_1", v1.ID, "", time.Now().UTC())
	d2 := testDeployment(t, root, "d_2", v2.ID, d1.ID, time.Now().UTC())

	removed := []string{}
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{
			managedFor(v2, "current"), managedFor(v1, "parent"), managedFor(v3, "old"),
		}, nil
	}
	RemoveExecution = func(name string) error {
		removed = append(removed, name)
		return nil
	}

	box := manifest.BoxConfig{RetentionVersions: 10, RetentionParentsFor: time.Hour}
	if err := EnforceRetention(root, records.App{ID: "a_shop"}, box, d2); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(removed, []string{"old"}) {
		t.Fatalf("removed executions = %#v", removed)
	}
}

func TestEnforceRetentionPrunesOldVersionsWithoutRemovingImages(t *testing.T) {
	root, _, _ := deployFixture(t, false)
	for n := 1; n <= 5; n++ {
		id := "v_" + string(rune('0'+n))
		digest := "sha256:" + strings.Repeat(string(rune('a'+n)), 64)
		if n == 1 {
			digest = "sha256:" + strings.Repeat("f", 64)
		}
		if n == 3 {
			digest = "sha256:" + strings.Repeat("b", 64)
		}
		if n == 5 {
			digest = "sha256:" + strings.Repeat("d", 64)
		}
		if n == 2 {
			// v_2 is supplied by deployFixture.
			continue
		}
		testVersionWithDigest(t, root, id, digest)
	}
	d4 := testDeployment(t, root, "d_4", "v_4", "", time.Now().UTC())
	d5 := testDeployment(t, root, "d_5", "v_5", d4.ID, time.Now().UTC())
	var podmanCalls [][]string
	oldRuntimePodman := shipruntime.PodmanRun
	t.Cleanup(func() { shipruntime.PodmanRun = oldRuntimePodman })
	fakePodman := func(_ context.Context, args ...string) ([]byte, error) {
		podmanCalls = append(podmanCalls, append([]string(nil), args...))
		return nil, nil
	}
	shipruntime.PodmanRun = fakePodman
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	oldDelete, oldMaintain := deleteUploadRef, maintainAppRepo
	t.Cleanup(func() { deleteUploadRef, maintainAppRepo = oldDelete, oldMaintain })
	deleteUploadRef = func(string, string) error { return nil }
	maintainAppRepo = func(string) error { return nil }

	if err := EnforceRetention(root, records.App{ID: "a_shop"}, manifest.BoxConfig{RetentionVersions: 3, RetentionParentsFor: time.Hour}, d5); err != nil {
		t.Fatal(err)
	}
	for _, call := range podmanCalls {
		if len(call) > 0 && call[0] == "rmi" {
			t.Fatalf("retention removed an image: %#v", call)
		}
	}
	for _, id := range []string{"v_3", "v_4", "v_5"} {
		if _, err := os.Stat(filepath.Join(root, "apps", "a_shop", "versions", id)); err != nil {
			t.Fatalf("retained Version %s missing: %v", id, err)
		}
	}
	for _, id := range []string{"v_1", "v_2"} {
		if _, err := os.Stat(filepath.Join(root, "apps", "a_shop", "versions", id)); !os.IsNotExist(err) {
			t.Fatalf("pruned Version %s still exists, err=%v", id, err)
		}
	}
	if len(podmanCalls) != 0 {
		t.Fatalf("retention invoked Podman unexpectedly: %v", podmanCalls)
	}
}

func TestEnforceRetentionReapsPrunedUploadRefsAndMaintainsOnce(t *testing.T) {
	root, _, _ := deployFixture(t, false)
	v1 := testVersion(t, root, "v_1", "sha256:"+strings.Repeat("1", 64))
	v3 := testVersion(t, root, "v_3", "sha256:"+strings.Repeat("3", 64))
	current := testDeployment(t, root, "d_2", "v_2", "", time.Now().UTC())
	_ = v3

	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	deleted := []string{}
	maintained := 0
	oldDelete, oldMaintain := deleteUploadRef, maintainAppRepo
	t.Cleanup(func() { deleteUploadRef, maintainAppRepo = oldDelete, oldMaintain })
	deleteUploadRef = func(repo, request string) error {
		deleted = append(deleted, repo+":"+request)
		return nil
	}
	maintainAppRepo = func(repo string) error {
		maintained++
		return nil
	}

	if err := EnforceRetention(root, records.App{ID: "a_shop"}, manifest.BoxConfig{RetentionVersions: 1}, current); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deleted, []string{version.AppRepo(root, "a_shop") + ":" + v1.SourceRequest}) {
		t.Fatalf("deleted upload refs = %#v", deleted)
	}
	if maintained != 1 {
		t.Fatalf("repository maintenance count = %d, want 1", maintained)
	}
}

func TestReconcileAndDeployUseIdenticalCreateArgv(t *testing.T) {
	_, v, _ := deployFixture(t, false)
	oldHooks := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(oldHooks) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	oldPodman := shipruntime.PodmanRun
	t.Cleanup(func() { shipruntime.PodmanRun = oldPodman })
	var createArgv [][]string
	shipruntime.PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "create" {
			createArgv = append(createArgv, append([]string(nil), args...))
			return []byte("container"), nil
		}
		return nil, nil
	}

	if _, _, err := candidateSet("", v, ""); err != nil {
		t.Fatal(err)
	}
	deployArgv := createArgv[0]
	createArgv = nil
	if _, err := CreateProcessContainer("", v, v.Processes[0].Name); err != nil {
		t.Fatal(err)
	}
	if len(createArgv) != 1 || !reflect.DeepEqual(deployArgv, createArgv[0]) {
		t.Fatalf("deploy argv = %#v, reconcile argv = %#v", deployArgv, createArgv)
	}
}

func TestReconcileFailsClosedForMissingVersionAndContinuesOtherApps(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_other", Name: "other", CreatedAt: v.CreatedAt, Creator: "m_alice", Sponsor: "m_alice"}); err != nil {
		t.Fatal(err)
	}
	d := records.Deployment{Schema: 1, ID: "d_1", App: "a_other", Version: "v_99", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), TriggerOperationID: "op_other"}
	if err := records.CreateDeployment(root, d); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, "a_other", d.ID); err != nil {
		t.Fatal(err)
	}
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	removed := []string{}
	FindManaged = func(app string) ([]shipruntime.ManagedContainer, error) {
		if app == "a_other" {
			t.Fatal("missing Version App was inspected for runtime mutation")
		}
		return []shipruntime.ManagedContainer{managedFor(v, "healthy")}, nil
	}
	RemoveExecution = func(name string) error { removed = append(removed, name); return nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }

	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Fatalf("missing-authority App containers were changed: %v", removed)
	}
}

func TestReconcileRecreatesMissingCurrentAndKeepsUnhealthyRouteObserved(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	created := ""
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		if created == "" {
			return nil, nil
		}
		return []shipruntime.ManagedContainer{managedFor(v, created)}, nil
	}
	CreateProcessContainer = func(string, records.Version, string) (string, error) { created = "recreated"; return created, nil }
	ImageExists = func(string) bool { return true }
	ObservedPort = func(string, int) (int, error) { return 18081, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return errors.New("health endpoint failed") }
	CompileProjection = func(inputs []edge.AppInput) ([]byte, error) {
		if len(inputs) != 1 || inputs[0].ProcessPorts[v.Processes[0].Name] != 18081 || len(inputs[0].Routes) == 0 {
			t.Fatalf("unhealthy current was not projected from observed port: %#v", inputs)
		}
		return []byte(`{"ok":true}`), nil
	}
	ActivateProjection = func(string, []byte) error { return nil }

	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if created != "recreated" {
		t.Fatalf("created container = %q", created)
	}
}

func TestReconcileMissingCurrentImageLeavesDeadContainerUntouched(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	removed := []string{}
	created := false
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		dead := managedFor(v, "dead")
		dead.Running = false
		return []shipruntime.ManagedContainer{dead}, nil
	}
	ImageExists = func(digest string) bool { return digest == "not-the-current-image" }
	RemoveExecution = func(name string) error { removed = append(removed, name); return nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { created = true; return "new", nil }

	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if created || len(removed) != 0 {
		t.Fatalf("missing image mutated runtime: created=%v removed=%v", created, removed)
	}
	if !strings.Contains(output.String(), "current Version image is missing: "+v.ImageDigest) {
		t.Fatalf("missing image degradation not reported: %q", output.String())
	}
}

func TestReconcileReportsRevokedBindingAndRetainsRunningExecution(t *testing.T) {
	root, base, _ := deployFixture(t, true)
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_shop"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	target := base
	target.ID = "v_3"
	target.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}
	var err error
	target.SpecDigest, err = records.VersionSpecDigest(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateVersion(root, target); err != nil {
		t.Fatal(err)
	}
	current := records.Deployment{Schema: 1, ID: "d_2", App: target.App, Version: target.ID, Parent: "d_1", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), TriggerOperationID: "op_current"}
	if err := records.CreateDeployment(root, current); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, target.App, current.ID); err != nil {
		t.Fatal(err)
	}
	if err := records.RevokeResource(root, "db", target.App); err != nil {
		t.Fatal(err)
	}
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	managed := managedFor(target, "running")
	removed, created := false, false
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{managed}, nil
	}
	RemoveExecution = func(string) error { removed = true; return nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { created = true; return "new", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }

	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if removed || created {
		t.Fatalf("revoked binding changed runtime: removed=%v created=%v", removed, created)
	}
	message := output.String()
	if !strings.Contains(message, `Resource "db" grant for App "a_shop" was revoked`) || !strings.Contains(message, "existing running executions observed=1 and retained") {
		t.Fatalf("revocation was not reported with retained observation: %q", message)
	}
}

func TestReconcilePresentCurrentImageRemovesDeadContainerAndRecreates(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	removed := []string{}
	created := false
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		if created {
			return []shipruntime.ManagedContainer{managedFor(v, "new")}, nil
		}
		dead := managedFor(v, "dead")
		dead.Running = false
		return []shipruntime.ManagedContainer{dead}, nil
	}
	ImageExists = func(string) bool { return true }
	RemoveExecution = func(name string) error { removed = append(removed, name); return nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { created = true; return "new", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }

	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if !created || !reflect.DeepEqual(removed, []string{"dead"}) {
		t.Fatalf("replacement sequence: created=%v removed=%v", created, removed)
	}
}

func TestReconcileRemovesBrokenWarmParentButKeepsHealthyParent(t *testing.T) {
	root, currentVersion, _ := deployFixture(t, true)
	parentVersion := testVersion(t, root, "v_4", "sha256:"+strings.Repeat("4", 64))
	now := time.Now().UTC()
	parent := testDeployment(t, root, "d_4", parentVersion.ID, "", now)
	current := records.Deployment{Schema: 1, ID: "d_5", App: currentVersion.App, Version: currentVersion.ID, Parent: parent.ID, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(now), TriggerOperationID: "op_current"}
	if err := records.CreateDeployment(root, current); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteCurrent(root, current.App, current.ID); err != nil {
		t.Fatal(err)
	}
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	broken := managedFor(parentVersion, "broken-parent")
	healthy := managedFor(parentVersion, "healthy-parent")
	currentContainer := managedFor(currentVersion, "current")
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{broken, healthy, currentContainer}, nil
	}
	InspectHealthy = func(name string) bool { return name != "broken-parent" }
	removed := []string{}
	RemoveExecution = func(name string) error {
		removed = append(removed, name)
		return nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }

	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(removed, []string{"broken-parent"}) {
		t.Fatalf("removed executions = %#v", removed)
	}
	if !strings.Contains(output.String(), "repaired App=a_shop Version=v_4 execution=broken-parent") {
		t.Fatalf("broken warm parent repair was not reported: %q", output.String())
	}
}

func TestReconcileRemovesBrokenCurrentAndRecreatesInOnePass(t *testing.T) {
	root, version, _ := deployFixture(t, true)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	created := false
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		if created {
			return []shipruntime.ManagedContainer{managedFor(version, "recreated")}, nil
		}
		return []shipruntime.ManagedContainer{managedFor(version, "broken-current")}, nil
	}
	InspectHealthy = func(name string) bool { return name != "broken-current" }
	removed := []string{}
	RemoveExecution = func(name string) error {
		removed = append(removed, name)
		return nil
	}
	ImageExists = func(string) bool { return true }
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		created = true
		return "recreated", nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }

	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if !created || !reflect.DeepEqual(removed, []string{"broken-current"}) {
		t.Fatalf("broken current repair: created=%v removed=%v", created, removed)
	}
}

func TestReconcileNeverRemovesImagesOrVersions(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	testVersion(t, root, "v_1", "sha256:"+strings.Repeat("1", 64))
	testVersion(t, root, "v_3", "sha256:"+strings.Repeat("3", 64))
	writeBoxConfig(t, "domain = \"box.example\"\n[retention]\nversions = 1\nparents_for = \"1h\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{managedFor(v, "current")}, nil
	}
	ImageExists = func(string) bool { return true }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error { return nil }
	rmiCalls := 0
	oldRuntimePodman := shipruntime.PodmanRun
	t.Cleanup(func() { shipruntime.PodmanRun = oldRuntimePodman })
	shipruntime.PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "rmi" {
			rmiCalls++
		}
		return nil, nil
	}

	if err := RunReconcile(root); err != nil {
		t.Fatal(err)
	}
	if rmiCalls != 0 {
		t.Fatalf("reconcile made %d rmi calls", rmiCalls)
	}
	for _, id := range []string{"v_1", "v_2", "v_3"} {
		if _, err := os.Stat(filepath.Join(root, "apps", "a_shop", "versions", id)); err != nil {
			t.Fatalf("reconcile removed Version %s: %v", id, err)
		}
	}
}

func TestReconcileSkipsEdgeWhenCaddySocketIsAbsent(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	socket := "/tmp/ship-reconcile-missing-caddy.sock"
	_ = os.Remove(socket)
	writeBoxConfig(t, "domain = \"box.example\"\nedge = { admin_socket = \""+socket+"\" }\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{managedFor(v, "current")}, nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = edge.CompileProjection
	ActivateProjection = edge.Activate

	var output bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if err := RunReconcile(root); err != nil {
		t.Fatalf("reconcile error = %v", err)
	}
	if !strings.Contains(output.String(), "edge activation skipped: caddy not yet available; a following reconcile applies routes") {
		t.Fatalf("reconcile note missing from log: %q", output.String())
	}
}

func TestReconcileFailsWhenCaddyRejectsConfig(t *testing.T) {
	root, v, _ := deployFixture(t, true)
	writeBoxConfig(t, "domain = \"box.example\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{managedFor(v, "current")}, nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) { return []byte(`{"ok":true}`), nil }
	ActivateProjection = func(string, []byte) error {
		return &edge.ActivationError{StatusCode: 400, BodyTail: "invalid config"}
	}

	if err := RunReconcile(root); err == nil {
		t.Fatal("reconcile accepted Caddy config rejection")
	}
}

func TestDeployRetentionWarningRunsAfterWatchWithoutFailing(t *testing.T) {
	root, v, op := deployFixture(t, true)
	testVersion(t, root, "v_1", "sha256:"+strings.Repeat("1", 64))
	writeBoxConfig(t, "domain = \"box.example\"\n[retention]\nversions = 1\nparents_for = \"1h\"\n")
	old := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(old) })
	events := []string{}
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		events = append(events, "create")
		return "candidate", nil
	}
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { events = append(events, "ready"); return nil }
	CompileProjection = func([]edge.AppInput) ([]byte, error) {
		events = append(events, "compile")
		return []byte(`{"ok":true}`), nil
	}
	ActivateProjection = func(string, []byte) error { events = append(events, "activate"); return nil }
	WatchServing = func([]records.Route) error { events = append(events, "watch"); return nil }
	oldRemove := removeVersionDirectory
	t.Cleanup(func() { removeVersionDirectory = oldRemove })
	removeVersionDirectory = func(string) error { events = append(events, "retention"); return errors.New("history busy") }

	if err := RunDeploy(root, op); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(events, []string{"create", "ready", "compile", "activate", "watch", "retention"}) {
		t.Fatalf("events = %#v", events)
	}
	result, err := records.LoadOperationResult(root, op.ID)
	if err != nil || !result.Success || result.Stage != "retention_degraded" || result.Error != nil {
		t.Fatalf("result = %#v, err=%v", result, err)
	}
	if result.Payload.VersionID != v.ID {
		t.Fatalf("result payload = %#v", result.Payload)
	}
}

func testVersion(t *testing.T, root, id, digest string) records.Version {
	t.Helper()
	return testVersionWithDigest(t, root, id, digest)
}

func testVersionWithDigest(t *testing.T, root, id, digest string) records.Version {
	t.Helper()
	v := records.Version{Schema: 1, ID: id, App: "a_shop", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Actor: "m_alice", Sponsor: "m_alice", SourceCommit: strings.Repeat("a", 40), SourceRequest: strings.Repeat("a", 26), ClientVersion: "test", ImageDigest: digest, Processes: []records.Process{{Name: "web", CommandForm: "none", Port: 8080}}, Routes: []records.Route{{Name: "web", Host: "shop.box.example", Path: "/", Process: "web"}}, Vars: map[string]string{}}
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

func testDeployment(t *testing.T, root, id, version, parent string, created time.Time) records.Deployment {
	t.Helper()
	d := records.Deployment{Schema: 1, ID: id, App: "a_shop", Version: version, Parent: parent, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(created), TriggerOperationID: "op_test"}
	if err := records.CreateDeployment(root, d); err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(id, "_5") || id == "d_2" {
		if err := records.WriteCurrent(root, d.App, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func managedFor(v records.Version, name string) shipruntime.ManagedContainer {
	return shipruntime.ManagedContainer{ID: name, Name: name, Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": v.App, "ship.version": v.ID, "ship.process": v.Processes[0].Name, "ship.spec": v.SpecDigest,
	}}
}

func writeBoxConfig(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", path)
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
