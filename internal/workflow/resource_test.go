package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
)

func TestResourceLifecycleUsesResourceLockAndKeepsGrantedBytes(t *testing.T) {
	root := t.TempDir()
	oldFindManaged := FindManaged
	t.Cleanup(func() { FindManaged = oldFindManaged })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	when := protocol.NewTimestamp(resourceTestTime())
	if err := records.CreateMember(root, records.Member{Schema: 1, ID: "m_owner", Name: "owner", Role: "owner", CreatedAt: when, PublicKeyFingerprints: []string{"SHA256:AA"}}); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: when, Creator: "m_owner", Sponsor: "m_owner"}); err != nil {
		t.Fatal(err)
	}

	resource, err := CreateResource(root, "sqlite", "shop-db")
	if err != nil || resource.Kind != "sqlite" {
		t.Fatalf("create = %#v, %v", resource, err)
	}
	database := filepath.Join(root, "resources", "r_shop-db", "data", "database.sqlite")
	if _, err := os.Stat(database); err != nil {
		t.Fatalf("sqlite data path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "locks", "resource-r_shop-db")); err != nil {
		t.Fatalf("resource lock: %v", err)
	}

	if _, err := GrantResource(root, "shop-db", "a_missing"); err == nil {
		t.Fatal("grant to missing App succeeded")
	}
	if _, err := GrantResource(root, "shop-db", "a_shop"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveResource(root, "shop-db"); !errors.Is(err, ErrResourceHasGrants) {
		t.Fatalf("remove with grant = %v", err)
	}
	if _, err := os.Stat(database); err != nil {
		t.Fatalf("refused remove changed Resource bytes: %v", err)
	}
	if _, err := RevokeResource(root, "shop-db", "a_shop"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveResource(root, "shop-db"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "resources", "r_shop-db")); !os.IsNotExist(err) {
		t.Fatalf("removed Resource still present, err=%v", err)
	}
}

func TestResourceRemoveBlocksRunningProjectedContainerButAllowsStopped(t *testing.T) {
	root, base, _ := deployFixture(t, true)
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_shop"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	version := base
	version.ID = "v_3"
	version.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}
	var err error
	version.SpecDigest, err = records.VersionSpecDigest(version)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CreateVersion(root, version); err != nil {
		t.Fatal(err)
	}
	if _, err := RevokeResource(root, "db", "a_shop"); err != nil {
		t.Fatal(err)
	}

	oldPodman := shipruntime.PodmanRun
	oldFindManaged := FindManaged
	t.Cleanup(func() { shipruntime.PodmanRun = oldPodman; FindManaged = oldFindManaged })
	state := "running"
	shipruntime.PodmanRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] != "ps" {
			return nil, nil
		}
		return []byte(`[{
			"Id":"container-id","Names":["ship-a_shop-v_3-web"],
			"Labels":{"ship.managed":"true","ship.app":"a_shop","ship.version":"v_3","ship.process":"web","ship.spec":"` + version.SpecDigest + `"},
			"State":"` + state + `"
		}]`), nil
	}

	for _, state = range []string{"running", "created", "paused", "mystery"} {
		err = RemoveResource(root, "db")
		var inUse *ResourceRunningContainersError
		if !errors.As(err, &inUse) || !errors.Is(err, ErrResourceInUse) || !strings.Contains(err.Error(), "container-id") {
			t.Fatalf("%s projected Resource remove = %v", state, err)
		}
		if _, err := os.Stat(filepath.Join(root, "resources", "r_db", "data", "database.sqlite")); err != nil {
			t.Fatalf("blocked %s remove changed Resource data: %v", state, err)
		}
	}
	state = "exited"
	if err := RemoveResource(root, "db"); err != nil {
		t.Fatalf("stopped projected Resource remove = %v", err)
	}
}

func TestBoundResourceLocksSerializeResourceRemoval(t *testing.T) {
	root, _, _ := deployFixture(t, true)
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite"}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	oldFindManaged := FindManaged
	t.Cleanup(func() { FindManaged = oldFindManaged })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	v := records.Version{App: "a_shop", Bindings: map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}}
	entered := make(chan struct{})
	release := make(chan struct{})
	startDone := make(chan error, 1)
	go func() {
		startDone <- withVersionResourceLocks(root, v, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered

	removeDone := make(chan error, 1)
	go func() { removeDone <- RemoveResource(root, "db") }()
	select {
	case err := <-removeDone:
		t.Fatalf("Resource remove entered while create/start window held lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}
	if err := <-removeDone; err != nil {
		t.Fatal(err)
	}
}

func TestKindSwapRefusesMatchingContainerReuseBeforeMutation(t *testing.T) {
	root, version, _ := deployFixture(t, true)
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_shop"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	version.Bindings = map[string]records.VersionBinding{"DATABASE": {Resource: "db", Kind: "sqlite"}}
	var err error
	version.SpecDigest, err = records.VersionSpecDigest(version)
	if err != nil {
		t.Fatal(err)
	}
	resource.Kind = "volume"
	if err := records.SaveResource(root, resource); err != nil {
		t.Fatal(err)
	}

	oldHooks := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(oldHooks) })
	managed := shipruntime.ManagedContainer{ID: "running", Running: true, Labels: map[string]string{
		"ship.managed": "true", "ship.app": version.App, "ship.version": version.ID,
		"ship.process": "web", "ship.spec": version.SpecDigest,
	}}
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) {
		return []shipruntime.ManagedContainer{managed}, nil
	}
	CreateProcessContainer = func(string, records.Version, string) (string, error) {
		t.Fatal("kind-swapped matching container was recreated")
		return "", nil
	}
	RemoveExecution = func(string) error {
		t.Fatal("kind-swapped matching container was removed")
		return nil
	}

	_, _, err = ensureProcessContainer(root, version, "web", []shipruntime.ManagedContainer{managed})
	if !errors.Is(err, shipruntime.ErrResourceKindChanged) || !strings.Contains(err.Error(), `Resource "db"`) {
		t.Fatalf("kind-swapped reuse error = %v", err)
	}
}

func TestResourceListIsNameSorted(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"z-files", "a-db"} {
		if _, err := CreateResource(root, "volume", name); err != nil {
			t.Fatal(err)
		}
	}
	resources, err := ListResources(root)
	if err != nil || len(resources) != 2 || resources[0].Name != "a-db" || resources[1].Name != "z-files" {
		t.Fatalf("resources = %#v, %v", resources, err)
	}
}

func TestDeployCandidateCleanupAndRetentionLeaveResourceDataUntouched(t *testing.T) {
	root, _, op := deployFixture(t, true)
	resource := records.Resource{Schema: 1, ID: "r_db", Name: "db", Kind: "sqlite", Grants: []string{"a_shop"}}
	if err := records.CreateResource(root, resource); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(root, "resources", "r_db", "data", "database.sqlite")
	original := []byte("resource-bytes-must-survive")
	if err := os.WriteFile(database, original, 0600); err != nil {
		t.Fatal(err)
	}
	oldHooks := saveWorkflowHooks()
	t.Cleanup(func() { restoreWorkflowHooks(oldHooks) })
	FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }
	CreateProcessContainer = func(string, records.Version, string) (string, error) { return "candidate", nil }
	ObservedPort = func(string, int) (int, error) { return 18080, nil }
	ReadinessGate = func(records.Version, string, string, int) error { return errors.New("candidate unhealthy") }
	RemoveExecution = func(name string) error {
		if strings.Contains(name, "resources") {
			t.Fatalf("candidate cleanup was given a Resource path: %q", name)
		}
		return nil
	}
	config := filepath.Join(t.TempDir(), "box.toml")
	if err := os.WriteFile(config, []byte("domain = \"box.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIP_BOX_CONFIG", config)
	if err := RunDeploy(root, op); err == nil {
		t.Fatal("unhealthy candidate was accepted")
	}
	testVersion(t, root, "v_1", "sha256:"+strings.Repeat("1", 64))
	d, err := records.LoadDeployment(root, "a_shop", "d_1")
	if err != nil {
		t.Fatal(err)
	}
	oldDelete, oldMaintain := deleteUploadRef, maintainAppRepo
	t.Cleanup(func() { deleteUploadRef, maintainAppRepo = oldDelete, oldMaintain })
	deleteUploadRef = func(string, string) error { return nil }
	maintainAppRepo = func(string) error { return nil }
	if err := EnforceRetention(root, records.App{ID: "a_shop"}, manifest.BoxConfig{RetentionVersions: 1}, d); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(database)
	if err != nil || string(after) != string(original) {
		t.Fatalf("Resource bytes changed during candidate cleanup or retention: %q, %v", after, err)
	}
}

func resourceTestTime() (t time.Time) {
	return time.Date(2026, 8, 6, 12, 0, 0, 1, time.UTC)
}
