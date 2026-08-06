package records

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ship/internal/protocol"
)

func testVersion() Version {
	v := Version{Schema: 1, ID: "v_1", App: "a_shop", CreatedAt: protocol.NewTimestamp(testTime()), Actor: "m_alice", Sponsor: "m_alice", SourceCommit: "0123456789012345678901234567890123456789", SourceRequest: strings.Repeat("a", 26), ClientVersion: "ship/test", ImageDigest: "sha256:" + hex.EncodeToString(make([]byte, 32)), Processes: []Process{{Name: "web", CommandForm: "shell", Shell: "./start", Port: 8080}}, Routes: []Route{{Name: "default", Host: "shop.example.com", Path: "/", Process: "web"}}, Vars: map[string]string{"B": "2", "A": "1"}}
	v.SpecDigest, _ = VersionSpecDigest(v)
	return v
}

func testTime() time.Time { return time.Date(2026, 8, 4, 12, 0, 0, 123456789, time.UTC) }

func testMember() Member {
	return Member{Schema: 1, ID: "m_alice", Name: "alice", Role: "owner", CreatedAt: protocol.NewTimestamp(testTime()), PublicKeyFingerprints: []string{"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}
}

func testApp() App {
	return App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: protocol.NewTimestamp(testTime()), Creator: "m_alice", Sponsor: "m_alice"}
}

func testResource() Resource {
	return Resource{Schema: 1, ID: "r_shop-db", Name: "shop-db", Kind: "sqlite", Policy: map[string]string{}, Grants: []string{"a_shop"}}
}

func TestRecordAndProtocolResultUseIdenticalCreatedAtEncoding(t *testing.T) {
	instant := time.Date(2026, 8, 4, 12, 0, 0, 123456780, time.UTC)
	app := App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: protocol.NewTimestamp(instant), Creator: "m_alice", Sponsor: "m_alice"}
	result := protocol.AppRecordResult{ID: app.ID, Name: app.Name, CreatedAt: protocol.NewTimestamp(instant), Creator: app.Creator, Sponsor: app.Sponsor}
	var recordJSON, resultJSON struct {
		CreatedAt string `json:"created_at"`
	}
	appBytes, err := json.Marshal(app)
	if err != nil {
		t.Fatal(err)
	}
	resultBytes, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(appBytes, &recordJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(resultBytes, &resultJSON); err != nil {
		t.Fatal(err)
	}
	if recordJSON.CreatedAt != resultJSON.CreatedAt {
		t.Fatalf("record created_at = %q, result created_at = %q", recordJSON.CreatedAt, resultJSON.CreatedAt)
	}
	if recordJSON.CreatedAt != "2026-08-04T12:00:00.123456780Z" {
		t.Fatalf("created_at = %q", recordJSON.CreatedAt)
	}
}

func TestStrictReaderRejectsInvalidDocuments(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{"unknown field", `{"schema":1,"id":"a_shop","name":"shop","created_at":"2026-08-04T12:00:00.123456789Z","creator":"m_alice","sponsor":"m_alice","x":1}`},
		{"duplicate key", `{"schema":1,"id":"a_shop","id":"a_shop","name":"shop","created_at":"2026-08-04T12:00:00.123456789Z","creator":"m_alice","sponsor":"m_alice"}`},
		{"trailing input", `{"schema":1,"id":"a_shop","name":"shop","created_at":"2026-08-04T12:00:00.123456789Z","creator":"m_alice","sponsor":"m_alice"}{}`},
		{"wrong kind", `{"schema":1,"id":"m_shop","name":"shop","created_at":"2026-08-04T12:00:00.123456789Z","creator":"m_alice","sponsor":"m_alice"}`},
		{"bad schema", `{"schema":2,"id":"a_shop","name":"shop","created_at":"2026-08-04T12:00:00.123456789Z","creator":"m_alice","sponsor":"m_alice"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.json")
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			var got App
			if err := readRecord(path, &got, func() error { return validateApp(got) }); err == nil {
				t.Fatal("accepted invalid record")
			}
		})
	}
}

func TestRoundTripPreservesBytes(t *testing.T) {
	root := t.TempDir()
	m := testMember()
	if err := CreateMember(root, m); err != nil {
		t.Fatal(err)
	}
	mPath := filepath.Join(root, "members", m.ID, "member.json")
	mBytes, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := LoadMember(root, m.ID); err != nil || !reflect.DeepEqual(got, m) {
		t.Fatalf("member round trip: %#v %v", got, err)
	}
	if err := CreateApp(root, testApp()); err != nil {
		t.Fatal(err)
	}
	aPath := filepath.Join(root, "apps", "a_shop", "app.json")
	aBytes, err := os.ReadFile(aPath)
	if err != nil {
		t.Fatal(err)
	}
	a := testApp()
	if got, err := LoadApp(root, a.Name); err != nil || got != a {
		t.Fatalf("app round trip: %#v %v", got, err)
	}
	if string(mBytes) != string(mustEncode(t, m)) || string(aBytes) != string(mustEncode(t, a)) {
		t.Fatal("record bytes are not deterministic")
	}
}

func mustEncode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := encodeRecord(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestImmutableAndCreateRefuseReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record.json")
	if err := WriteImmutableFile(path, []byte("one\n")); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(WriteImmutableFile(path, []byte("two\n")), ErrAlreadyExists) {
		t.Fatal("immutable writer replaced existing file")
	}
	root := t.TempDir()
	if err := CreateApp(root, testApp()); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(CreateApp(root, testApp()), ErrAlreadyExists) {
		t.Fatal("second app create was accepted")
	}
}

func TestAppLockExcludesConcurrentLocker(t *testing.T) {
	root := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- WithAppLock(root, "a_shop", func() error { close(entered); <-release; return nil })
	}()
	<-entered
	secondDone := make(chan error, 1)
	go func() { secondDone <- WithAppLock(root, "a_shop", func() error { return nil }) }()
	select {
	case <-secondDone:
		t.Fatal("second locker entered early")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("first locker did not finish")
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("second locker did not finish")
	}
}

func TestVersionRoundTripDigestAndImmutableAllocation(t *testing.T) {
	root := t.TempDir()
	v := testVersion()
	if err := CreateVersion(root, v); err != nil {
		t.Fatal(err)
	}
	got, err := LoadVersion(root, v.App, v.ID)
	if err != nil || got.SpecDigest != v.SpecDigest {
		t.Fatalf("version = %#v, %v", got, err)
	}
	if err := CreateVersion(root, v); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("replacement error = %v", err)
	}
	changed := v
	changed.Processes = append([]Process(nil), v.Processes...)
	changed.Processes[0].Port = 8081
	d, err := VersionSpecDigest(changed)
	if err != nil || d == v.SpecDigest {
		t.Fatalf("changed digest = %q, %v", d, err)
	}
	if d2, _ := VersionSpecDigest(v); d2 != v.SpecDigest {
		t.Fatalf("digest is not stable")
	}
}

func TestResourceRoundTripAndGrantMutations(t *testing.T) {
	root := t.TempDir()
	r := testResource()
	if err := CreateResource(root, r); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "resources", r.ID, "data", "database.sqlite")); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadResource(root, r.Name); err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("resource = %#v, %v", got, err)
	}
	if err := GrantResource(root, r.Name, "a_api"); err != nil {
		t.Fatal(err)
	}
	if err := RevokeResource(root, r.Name, "a_shop"); err != nil {
		t.Fatal(err)
	}
	got, err := LoadResource(root, r.Name)
	if err != nil || !reflect.DeepEqual(got.Grants, []string{"a_api"}) {
		t.Fatalf("grants = %#v, %v", got.Grants, err)
	}
	resources, err := ListResources(root)
	if err != nil || len(resources) != 1 || resources[0].Name != r.Name {
		t.Fatalf("resources = %#v, %v", resources, err)
	}
}

func TestResourceStrictValidationAndVersionBindings(t *testing.T) {
	r := testResource()
	r.Grants = []string{"a_shop", "a_shop"}
	if err := validateResource(r); err == nil {
		t.Fatal("duplicate grant accepted")
	}
	v := testVersion()
	v.Bindings = map[string]VersionBinding{"DB": {Resource: "shop-db", Kind: "sqlite"}}
	v.SpecDigest, _ = VersionSpecDigest(v)
	if err := validateVersion(v); err != nil {
		t.Fatal(err)
	}
	v.Bindings["A"] = VersionBinding{Resource: "other", Kind: "volume"}
	v.SpecDigest, _ = VersionSpecDigest(v)
	if err := validateVersion(v); err == nil {
		t.Fatal("binding and variable collision accepted")
	}
}

func TestVersionSpecDigestCanonicalizesExecutionInputs(t *testing.T) {
	base := testVersion()
	if same, err := VersionSpecDigest(base); err != nil || same != base.SpecDigest {
		t.Fatalf("same spec digest = %q, %v", same, err)
	}
	withSecond := base
	withSecond.Processes = append(append([]Process(nil), base.Processes...), Process{Name: "api", CommandForm: "none", Port: 9090})
	withSecond.Routes = append(append([]Route(nil), base.Routes...), Route{Name: "api", Host: "shop.example.com", Path: "/api", Process: "api"})
	secondDigest, err := VersionSpecDigest(withSecond)
	if err != nil || secondDigest == base.SpecDigest {
		t.Fatalf("adding a process did not change digest: %q, %v", secondDigest, err)
	}
	reordered := withSecond
	reordered.Processes = []Process{withSecond.Processes[1], withSecond.Processes[0]}
	reordered.Routes = []Route{withSecond.Routes[1], withSecond.Routes[0]}
	reordered.Vars = map[string]string{"A": "1", "B": "2"}
	reorderedDigest, err := VersionSpecDigest(reordered)
	if err != nil || reorderedDigest != secondDigest {
		t.Fatalf("reordered spec digest = %q, want %q, err=%v", reorderedDigest, secondDigest, err)
	}
}

func TestVersionValidationRejectsRouteWithoutProcess(t *testing.T) {
	v := testVersion()
	v.Routes[0].Process = "api"
	v.SpecDigest, _ = VersionSpecDigest(v)
	if err := validateVersion(v); err == nil {
		t.Fatal("accepted route naming an absent process")
	}
}

func TestVersionValidationRejectsInvalidSourceProvenance(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Version)
	}{
		{"uppercase commit", func(v *Version) { v.SourceCommit = strings.Repeat("A", 40) }},
		{"bad source request", func(v *Version) { v.SourceRequest = "not-a-request" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := testVersion()
			tc.edit(&v)
			if err := validateVersion(v); err == nil {
				t.Fatal("accepted invalid source provenance")
			}
		})
	}
}

func TestVersionValidationRejectsIndistinguishableRoutes(t *testing.T) {
	v := testVersion()
	v.Routes = append(v.Routes, Route{Name: "api", Host: "shop.example.com", Path: "/", Process: "web"})
	v.SpecDigest, _ = VersionSpecDigest(v)
	if err := validateVersion(v); err == nil || !strings.Contains(err.Error(), "default") || !strings.Contains(err.Error(), "api") {
		t.Fatalf("error = %v, want both route names", err)
	}
}

func TestVersionValidationAllowsNonRoutedProcessWithoutPort(t *testing.T) {
	v := testVersion()
	v.Processes = append(v.Processes, Process{Name: "worker", CommandForm: "exec", Exec: []string{"worker"}})
	v.SpecDigest, _ = VersionSpecDigest(v)
	if err := validateVersion(v); err != nil {
		t.Fatal(err)
	}
}

func TestNextVersionIDUsesHighestPresentID(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "apps", "a_shop", "versions")
	if err := os.MkdirAll(filepath.Join(dir, "v_1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "v_3"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := NextVersionID(root, "a_shop")
	if err != nil || got != "v_4" {
		t.Fatalf("next = %q, %v", got, err)
	}
}

func TestDeploymentRoundTripImmutableAndMonotonic(t *testing.T) {
	root := t.TempDir()
	d := Deployment{Schema: 1, ID: "d_1", App: "a_shop", Version: "v_1", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(testTime()), TriggerOperationID: "op_aaaaaaaa"}
	if err := CreateDeployment(root, d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "apps", "a_shop", "deployments", "d_1.json")); err != nil {
		t.Fatal(err)
	}
	got, err := LoadDeployment(root, d.App, d.ID)
	if err != nil || got != d {
		t.Fatalf("deployment = %#v, %v", got, err)
	}
	if err := CreateDeployment(root, d); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("replacement error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "a_shop", "deployments", "d_3.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := NextDeploymentID(root, d.App)
	if err != nil || next != "d_4" {
		t.Fatalf("next deployment = %q, %v", next, err)
	}
}

func TestCurrentRefAndListApps(t *testing.T) {
	root := t.TempDir()
	if _, err := ReadCurrent(root, "a_shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing current = %v", err)
	}
	if err := CreateApp(root, testApp()); err != nil {
		t.Fatal(err)
	}
	if err := WriteCurrent(root, "a_shop", "d_7"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "apps", "a_shop", "current"))
	if err != nil || string(b) != "d_7\n" {
		t.Fatalf("current bytes = %q, %v", b, err)
	}
	if got, err := ReadCurrent(root, "a_shop"); err != nil || got != "d_7" {
		t.Fatalf("current = %q, %v", got, err)
	}
	apps, err := ListApps(root)
	if err != nil || len(apps) != 1 || apps[0] != testApp() {
		t.Fatalf("apps = %#v, %v", apps, err)
	}
}

func TestOperationRoundTripIDAndImmutability(t *testing.T) {
	root := t.TempDir()
	id, err := NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) < 8 || !operationIDPattern.MatchString(id) {
		t.Fatalf("operation ID = %q", id)
	}
	r := OperationRequest{Schema: 1, ID: id, Action: "version.create", App: "a_shop", Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(testTime()), Commit: "0123456789012345678901234567890123456789", SourceRequest: strings.Repeat("a", 26)}
	if err := CreateOperationRequest(root, r); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadOperationRequest(root, id); err != nil || got.ID != id {
		t.Fatalf("request = %#v, %v", got, err)
	}
	res := OperationResult{Schema: 1, ID: id, Action: r.Action, Success: true, StartTime: protocol.NewTimestamp(testTime()), EndTime: protocol.NewTimestamp(testTime().Add(time.Second)), Stage: "complete", Payload: OperationPayload{VersionID: "v_1"}}
	if err := WriteOperationResult(root, res); err != nil {
		t.Fatal(err)
	}
	if err := WriteOperationResult(root, res); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("result replacement = %v", err)
	}
	if got, err := LoadOperationResult(root, id); err != nil || got.Payload.VersionID != "v_1" {
		t.Fatalf("result = %#v, %v", got, err)
	}
	if _, err := LoadOperationResult(root, "op_aaaaaaaa"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing result = %v", err)
	}
}

func testDeployment(id, version, parent string) Deployment {
	return Deployment{Schema: 1, ID: id, App: "a_shop", Version: version, Parent: parent, Actor: "m_alice", Sponsor: "m_alice", CreatedAt: protocol.NewTimestamp(testTime()), TriggerOperationID: "op_aaaaaaaa"}
}

func TestListHistorySortsNumericIDsAndRejectsMalformedRecords(t *testing.T) {
	root := t.TempDir()
	if err := CreateApp(root, testApp()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"v_10", "v_2", "v_1"} {
		version := testVersion()
		version.ID = id
		version.SpecDigest, _ = VersionSpecDigest(version)
		if err := CreateVersion(root, version); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"d_10", "d_2", "d_1"} {
		if err := CreateDeployment(root, testDeployment(id, "v_1", "")); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := ListVersions(root, "a_shop")
	if err != nil || len(versions) != 3 || versions[0].ID != "v_1" || versions[1].ID != "v_2" || versions[2].ID != "v_10" {
		t.Fatalf("versions = %#v, %v", versions, err)
	}
	deployments, err := ListDeployments(root, "a_shop")
	if err != nil || len(deployments) != 3 || deployments[0].ID != "d_1" || deployments[1].ID != "d_2" || deployments[2].ID != "d_10" {
		t.Fatalf("deployments = %#v, %v", deployments, err)
	}
	path := filepath.Join(root, "apps", "a_shop", "versions", "v_2", "version.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data[:len(data)-1], []byte(`,"unexpected":true}`)...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := func() error { _, err := ListVersions(root, "a_shop"); return err }(); err == nil || !strings.Contains(err.Error(), "v_2") {
		t.Fatalf("malformed Version error = %v", err)
	}
}

func TestParentVersionResolvesCurrentParent(t *testing.T) {
	root := t.TempDir()
	if err := CreateApp(root, testApp()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"v_1", "v_2"} {
		version := testVersion()
		version.ID = id
		version.SpecDigest, _ = VersionSpecDigest(version)
		if err := CreateVersion(root, version); err != nil {
			t.Fatal(err)
		}
	}
	if err := CreateDeployment(root, testDeployment("d_1", "v_1", "")); err != nil {
		t.Fatal(err)
	}
	if err := CreateDeployment(root, testDeployment("d_3", "v_2", "d_1")); err != nil {
		t.Fatal(err)
	}
	if err := WriteCurrent(root, "a_shop", "d_3"); err != nil {
		t.Fatal(err)
	}
	deploymentID, versionID, err := ParentVersion(root, "a_shop")
	if err != nil || deploymentID != "d_1" || versionID != "v_1" {
		t.Fatalf("parent = %q, %q, %v", deploymentID, versionID, err)
	}
}

func TestParentVersionRefusesNoParentAndNoCurrent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		current     string
		wantCurrent bool
	}{
		{name: "no current"},
		{name: "no parent", current: "d_1", wantCurrent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := CreateApp(root, testApp()); err != nil {
				t.Fatal(err)
			}
			version := testVersion()
			if err := CreateVersion(root, version); err != nil {
				t.Fatal(err)
			}
			if tc.wantCurrent {
				if err := CreateDeployment(root, testDeployment(tc.current, version.ID, "")); err != nil {
					t.Fatal(err)
				}
				if err := WriteCurrent(root, "a_shop", tc.current); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := ParentVersion(root, "a_shop"); !errors.Is(err, ErrParentNotFound) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestHistoryListsRefuseAbsentApp(t *testing.T) {
	root := t.TempDir()
	if _, err := ListVersions(root, "a_missing"); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("versions error = %v", err)
	}
	if _, err := ListDeployments(root, "a_missing"); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("deployments error = %v", err)
	}
}
