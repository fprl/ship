package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validRequest() []byte {
	h := sha256.Sum256(nil)
	return []byte(`{"protocol":1,"request_id":"r1","action":"app.create","app":"demo","args":{"name":"demo"},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
}

func TestRequestRoundTrip(t *testing.T) {
	req, body, err := DecodeRequest(validRequest())
	if err != nil {
		t.Fatal(err)
	}
	if req.Action != "app.create" || len(body) != 0 {
		t.Fatalf("decoded request = %#v, %q", req, body)
	}
	args, ok := req.TypedArgs().(*AppCreateArgs)
	if !ok || args.Name != "demo" {
		t.Fatalf("typed args = %#v", req.TypedArgs())
	}
}

func TestRequestRejectsUnknownField(t *testing.T) {
	data := bytes.Replace(validRequest(), []byte(`"client_version":"test"`), []byte(`"client_version":"test","extra":1`), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsTrailingHeaderJSON(t *testing.T) {
	data := bytes.Replace(validRequest(), []byte("}\n"), []byte("} {}\n"), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsAnyBody(t *testing.T) {
	data := bytes.Replace(validRequest(), []byte(`"body_kind":"none"`), []byte(`"body_kind":"git-pack"`), 1)
	assertCode(t, data, CodeProtocolViolation)
	data = bytes.Replace(validRequest(), []byte(`"body_bytes":0`), []byte(`"body_bytes":1`), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsOversizedHeader(t *testing.T) {
	data := append([]byte(`{"protocol":1,"request_id":"r1","action":"app.create","app":"demo","args":{"name":"demo"},"body_kind":"none","body_bytes":0,"body_sha256":"`), bytes.Repeat([]byte("a"), MaxHeaderBytes)...)
	data = append(data, []byte(`","client_version":"test"}`+"\n")...)
	assertCode(t, data, CodeProtocolViolation)
}

func TestErrorEnvelopeJSONShape(t *testing.T) {
	var out bytes.Buffer
	if err := EncodeResponse(&out, NewNotImplemented("r1", "app.create")); err != nil {
		t.Fatal(err)
	}
	want := `{"protocol":1,"request_id":"r1","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.create"}}}` + "\n"
	if out.String() != want {
		t.Fatalf("response = %q, want %q", out.String(), want)
	}
}

func TestVersionCreateArgsAndResults(t *testing.T) {
	h := sha256.Sum256(nil)
	commit := strings.Repeat("a", 40)
	sourceRequest := strings.Repeat("b", 20)
	data := []byte(`{"protocol":1,"request_id":"r1","action":"version.create","app":"demo","args":{"commit":"` + commit + `","source_request":"` + sourceRequest + `","message":"hello"},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
	req, _, err := DecodeRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	if args, ok := req.TypedArgs().(*VersionCreateArgs); !ok || args.Commit != commit || args.SourceRequest != sourceRequest || args.Message != "hello" {
		t.Fatalf("version args = %#v", req.TypedArgs())
	}
	if _, err := DecodeResult("version.create", json.RawMessage(`{"operation":"op_x"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeResult("operation.inspect", json.RawMessage(`{"operation":"op_x","action":"version.create"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestTypedArgsRejectUnknownFieldAndBodyBound(t *testing.T) {
	data := validRequest()
	data = bytes.Replace(data, []byte(`"action":"app.create"`), []byte(`"action":"version.create"`), 1)
	data = bytes.Replace(data, []byte(`"args":{"name":"demo"}`), []byte(`"args":{"commit":"`+strings.Repeat("a", 40)+`","source_request":"`+strings.Repeat("b", 20)+`","extra":1}`), 1)
	assertCode(t, data, CodeProtocolViolation)
	for _, field := range []string{
		`"commit":"` + strings.Repeat("A", 40) + `","source_request":"` + strings.Repeat("b", 20) + `"`,
		`"commit":"` + strings.Repeat("a", 40) + `","source_request":"bad"`,
	} {
		bad := bytes.Replace(validRequest(), []byte(`"action":"app.create"`), []byte(`"action":"version.create"`), 1)
		bad = bytes.Replace(bad, []byte(`"args":{"name":"demo"}`), []byte(`{"ARGS"}`), 1)
		bad = bytes.Replace(bad, []byte("ARGS"), []byte(field), 1)
		assertCode(t, bad, CodeProtocolViolation)
	}
}

func TestDeployArgsRequireVersionAndRejectUnknownFields(t *testing.T) {
	h := sha256.Sum256(nil)
	hexDigest := hex.EncodeToString(h[:])
	base := `{"protocol":1,"request_id":"r1","action":"deploy","app":"demo","args":ARGS,"body_kind":"none","body_bytes":0,"body_sha256":"` + hexDigest + `","client_version":"test"}`
	for _, input := range []string{strings.Replace(base, "ARGS", `{}`, 1), strings.Replace(base, "ARGS", `{"version":"v_1","extra":true}`, 1)} {
		assertCode(t, []byte(input+"\n"), CodeProtocolViolation)
	}
	valid := strings.Replace(base, "ARGS", `{"version":"v_1"}`, 1)
	req, _, err := DecodeRequest([]byte(valid + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	args, ok := req.TypedArgs().(*DeployArgs)
	if !ok || args.Version != "v_1" {
		t.Fatalf("deploy args = %#v", req.TypedArgs())
	}
}

func TestRollbackArgsHaveNoVersionAndCarryOperationResult(t *testing.T) {
	h := sha256.Sum256(nil)
	data := []byte(`{"protocol":1,"request_id":"r1","action":"rollback","app":"demo","args":{},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
	req, _, err := DecodeRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := req.TypedArgs().(*RollbackArgs); !ok {
		t.Fatalf("rollback args = %#v", req.TypedArgs())
	}
	value, err := DecodeResult("rollback", json.RawMessage(`{"operation":"op_rollback"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result, ok := value.(RollbackResult); !ok || result.Operation != "op_rollback" {
		t.Fatalf("rollback result = %#v", value)
	}
}

func TestHistoryArgsAndResultsStrictRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		action string
		args   ActionArgs
	}{
		{"version.list", &VersionListArgs{}},
		{"version.inspect", &VersionInspectArgs{Version: "v_1"}},
		{"deployment.list", &DeploymentListArgs{}},
	} {
		b, err := json.Marshal(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(nil)
		req := []byte(`{"protocol":1,"request_id":"r1","action":"` + tc.action + `","app":"demo","args":` + string(b) + `,"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
		decoded, _, err := DecodeRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.TypedArgs() == nil {
			t.Fatalf("%s args were not typed", tc.action)
		}
	}
	commit := strings.Repeat("a", 40)
	sourceRequest := strings.Repeat("b", 20)
	listJSON, _ := json.Marshal(VersionListResult{Versions: []VersionSummary{{ID: "v_1", CreatedAt: NewTimestamp(time.Now().UTC()), Actor: "m_a", SourceCommit: commit, SourceRequest: sourceRequest}}})
	value, err := DecodeResult("version.list", listJSON)
	if err != nil || value.(VersionListResult).Versions[0].SourceCommit != commit || value.(VersionListResult).Versions[0].SourceRequest != sourceRequest {
		t.Fatal(err)
	}
	projectionJSON, _ := json.Marshal(VersionInspectResult{Version: VersionProjection{Schema: 1, ID: "v_1", App: "a_demo", CreatedAt: NewTimestamp(time.Now().UTC()), Actor: "m_a", Sponsor: "m_a", SourceCommit: commit, SourceRequest: sourceRequest, ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat("a", 64), Processes: []VersionProcess{{Name: "web", CommandForm: "none"}}, Vars: map[string]string{}}})
	value, err = DecodeResult("version.inspect", projectionJSON)
	if err != nil || value.(VersionInspectResult).Version.SourceCommit != commit || value.(VersionInspectResult).Version.SourceRequest != sourceRequest {
		t.Fatal(err)
	}
	deploymentJSON, _ := json.Marshal(DeploymentListResult{Deployments: []DeploymentSummary{}})
	if _, err := DecodeResult("deployment.list", deploymentJSON); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DecodeRequest([]byte(`{"protocol":1,"request_id":"r1","action":"version.inspect","app":"demo","args":{"version":"v_1","extra":1},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(make([]byte, 32)) + `","client_version":"test"}` + "\n")); err == nil {
		t.Fatal("unknown history arg accepted")
	}
}

func TestResourceArgsAreTypedAndValidated(t *testing.T) {
	h := sha256.Sum256(nil)
	for _, tc := range []struct {
		action, args string
		want         ActionArgs
	}{
		{"resource.create", `{"kind":"sqlite","name":"shop-db"}`, &ResourceCreateArgs{}},
		{"resource.list", `{}`, &ResourceListArgs{}},
		{"resource.inspect", `{"name":"shop-db"}`, &ResourceInspectArgs{}},
		{"resource.grant", `{"name":"shop-db","app":"shop"}`, &ResourceGrantArgs{}},
		{"resource.revoke", `{"name":"shop-db","app":"shop"}`, &ResourceRevokeArgs{}},
		{"resource.remove", `{"name":"shop-db"}`, &ResourceRemoveArgs{}},
	} {
		data := []byte(`{"protocol":1,"request_id":"r1","action":"` + tc.action + `","app":"demo","args":` + tc.args + `,"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
		req, _, err := DecodeRequest(data)
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		if reflect.TypeOf(req.TypedArgs()) != reflect.TypeOf(tc.want) {
			t.Fatalf("%s args = %T", tc.action, req.TypedArgs())
		}
	}
	bad := []byte(`{"protocol":1,"request_id":"r1","action":"resource.create","app":"demo","args":{"kind":"disk","name":"shop-db"},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
	assertCode(t, bad, CodeProtocolViolation)
	for _, action := range []string{"resource.grant", "resource.revoke"} {
		bad = []byte(`{"protocol":1,"request_id":"r1","action":"` + action + `","app":"demo","args":{"name":"shop-db","app":"a_shop"},"body_kind":"none","body_bytes":0,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n")
		_, _, err := DecodeRequest(bad)
		if err == nil || !strings.Contains(err.Error(), `public App name "shop"`) {
			t.Fatalf("%s App ID error = %v", action, err)
		}
	}
}

func TestExtendedAppInspectAndDeploymentResultAreTyped(t *testing.T) {
	created := NewTimestamp(time.Date(2026, 8, 4, 12, 0, 0, 1, time.UTC))
	result, _ := json.Marshal(AppInspectResult{AppRecordResult: AppRecordResult{ID: "a_demo", Name: "demo", CreatedAt: created, Creator: "m_owner", Sponsor: "m_owner"}, Current: AppInspectCurrent{Deployment: "d_1", Version: "v_1"}, Processes: []AppInspectProcess{{Name: "web", Container: "ctr", Running: true, Port: 18080}}, Route: AppInspectRoute{Host: "demo.box.example"}})
	value, err := DecodeResult("app.inspect", result)
	if err != nil {
		t.Fatal(err)
	}
	inspect, ok := value.(AppInspectResult)
	if !ok || inspect.Current.Deployment != "d_1" || len(inspect.Processes) != 1 || inspect.Processes[0].Port != 18080 || inspect.Route.Host == "" {
		t.Fatalf("inspect result = %#v", value)
	}
	operationJSON, _ := json.Marshal(OperationInspectResult{Operation: "op_test", Action: "deploy", DeploymentID: "d_2", VersionID: "v_2"})
	value, err = DecodeResult("operation.inspect", operationJSON)
	if err != nil {
		t.Fatal(err)
	}
	operation := value.(OperationInspectResult)
	if operation.DeploymentID != "d_2" {
		t.Fatalf("operation result = %#v", operation)
	}
}

func assertCode(t *testing.T, data []byte, code string) {
	t.Helper()
	_, _, err := DecodeRequest(data)
	if err == nil {
		t.Fatal("DecodeRequest unexpectedly succeeded")
	}
	e, ok := err.(*Error)
	if !ok || e.Code != code {
		t.Fatalf("error = %#v, want code %q", err, code)
	}
}
