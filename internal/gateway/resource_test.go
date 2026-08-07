package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"ship/internal/protocol"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
	"ship/internal/version"
	"ship/internal/workflow"
)

func TestResourceGatewayDispatchLifecycleAndAuthorization(t *testing.T) {
	root := t.TempDir()
	setupApp(t, root)
	oldFindManaged := workflow.FindManaged
	t.Cleanup(func() { workflow.FindManaged = oldFindManaged })
	workflow.FindManaged = func(string) ([]shipruntime.ManagedContainer, error) { return nil, nil }

	created := run(t, "m_bootstrap", request(t, "resource.create", "", protocol.ResourceCreateArgs{Kind: "volume", Name: "shared-files"}))
	if !created.OK {
		t.Fatalf("resource.create = %#v", created)
	}
	var resource records.Resource
	if err := json.Unmarshal(created.Result, &resource); err != nil || resource.Name != "shared-files" || resource.Kind != "volume" {
		t.Fatalf("created Resource = %s, err=%v", created.Result, err)
	}
	listed := run(t, "m_bootstrap", request(t, "resource.list", "", protocol.ResourceListArgs{}))
	listValue, err := protocol.DecodeResult("resource.list", listed.Result)
	if !listed.OK || err != nil || len(listValue.(protocol.ResourceListResult).Resources) != 1 {
		t.Fatalf("resource.list wire result = %#v, err=%v", listed, err)
	}
	inspected := run(t, "m_bootstrap", request(t, "resource.inspect", "", protocol.ResourceInspectArgs{Name: "shared-files"}))
	inspectValue, err := protocol.DecodeResult("resource.inspect", inspected.Result)
	if !inspected.OK || err != nil || inspectValue.(protocol.ResourceResult).Name != "shared-files" {
		t.Fatalf("resource.inspect wire result = %#v, err=%v", inspected, err)
	}

	granted := run(t, "m_bootstrap", request(t, "resource.grant", "", protocol.ResourceGrantArgs{Name: "shared-files", App: "demo"}))
	if !granted.OK {
		t.Fatalf("resource.grant = %#v", granted)
	}
	refused := run(t, "m_bootstrap", request(t, "resource.remove", "", protocol.ResourceRemoveArgs{Name: "shared-files"}))
	if refused.OK || !strings.Contains(refused.Error.Message, "still grants App") {
		t.Fatalf("resource.remove with grant = %#v", refused)
	}
	if revoked := run(t, "m_bootstrap", request(t, "resource.revoke", "", protocol.ResourceRevokeArgs{Name: "shared-files", App: "demo"})); !revoked.OK {
		t.Fatalf("resource.revoke = %#v", revoked)
	}
	if removed := run(t, "m_bootstrap", request(t, "resource.remove", "", protocol.ResourceRemoveArgs{Name: "shared-files"})); !removed.OK {
		t.Fatalf("resource.remove = %#v", removed)
	}

	unauthorized := run(t, "m_missing", request(t, "resource.create", "", protocol.ResourceCreateArgs{Kind: "volume", Name: "not-created"}))
	if unauthorized.OK || unauthorized.Error.Code != protocol.CodeUnauthorized {
		t.Fatalf("unauthorized resource.create = %#v", unauthorized)
	}
}

func TestResourceErrorNamesRunningContainer(t *testing.T) {
	err := &workflow.ResourceRunningContainersError{
		Resource:   "shared-files",
		Containers: []string{"ship-a_demo-v_7-web"},
	}
	response := resourceError("request", "remove Resource", err)
	if response.OK || response.Error.Code != protocol.CodeProtocolViolation {
		t.Fatalf("resourceError response = %#v", response)
	}
	if !strings.Contains(response.Error.Message, "ship-a_demo-v_7-web") {
		t.Fatalf("resourceError message = %q", response.Error.Message)
	}
}

func TestVersionBindingValidationNamesCausesBeforePersistence(t *testing.T) {
	root := t.TempDir()
	setupApp(t, root)
	if _, err := workflow.CreateResource(root, "sqlite", "shop-db"); err != nil {
		t.Fatal(err)
	}
	oldGitRun := version.GitRun
	t.Cleanup(func() { version.GitRun = oldGitRun })
	version.GitRun = func(_ context.Context, _ string, _ []string, _ io.Reader, _ ...string) ([]byte, error) {
		return []byte("app = \"demo\"\nbox = \"proof.example\"\n[bindings]\nDB = \"shop-db\"\n"), nil
	}

	err := validateVersionBindings(root, "unused-repo", strings.Repeat("a", 40), "a_demo")
	if !errors.Is(err, errBindingResourceNotGranted) {
		t.Fatalf("ungranted binding error = %v", err)
	}
	if _, err := workflow.GrantResource(root, "shop-db", "a_demo"); err != nil {
		t.Fatal(err)
	}
	version.GitRun = func(_ context.Context, _ string, _ []string, _ io.Reader, _ ...string) ([]byte, error) {
		return []byte("app = \"demo\"\nbox = \"proof.example\"\n[vars]\nDB = \"value\"\n[bindings]\nDB = \"shop-db\"\n"), nil
	}
	err = validateVersionBindings(root, "unused-repo", strings.Repeat("a", 40), "a_demo")
	if !errors.Is(err, errBindingNamespaceCollision) {
		t.Fatalf("collision binding error = %v", err)
	}
}
