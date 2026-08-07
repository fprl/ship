package gateway

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ship/internal/client"
	"ship/internal/protocol"
	"ship/internal/records"
	"ship/internal/version"
)

func TestAppCreateInspectAndDuplicate(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	create := request(t, "app.create", "demo", protocol.AppCreateArgs{Name: "demo"})
	resp := run(t, "m_bootstrap", create)
	created, _ := protocol.DecodeResult("app.create", resp.Result)
	if !resp.OK || created.(protocol.AppRecordResult).ID != "a_demo" {
		t.Fatalf("create response = %#v", resp)
	}
	a, err := records.LoadApp(root, "demo")
	if err != nil || a.Creator != "m_bootstrap" || a.Sponsor != "m_bootstrap" {
		t.Fatalf("stored App = %#v, err=%v", a, err)
	}
	inspect := run(t, "m_bootstrap", request(t, "app.inspect", "demo", protocol.AppInspectArgs{Name: "demo"}))
	inspected, _ := protocol.DecodeResult("app.inspect", inspect.Result)
	appInspect := inspected.(protocol.AppInspectResult)
	if !inspect.OK || appInspect.ID != a.ID || !appInspect.CreatedAt.Equal(a.CreatedAt.Time) {
		t.Fatalf("inspect response = %#v, stored=%#v", inspect, a)
	}
	duplicate := run(t, "m_bootstrap", create)
	if duplicate.OK || duplicate.Error.Code != protocol.CodeAlreadyExists {
		t.Fatalf("duplicate response = %#v", duplicate)
	}
}

func TestHistoryReadsExposeTypedProjectionsAndParentChains(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(fixedTime()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		v := records.Version{Schema: 1, ID: fmt.Sprintf("v_%d", i), App: "a_demo", CreatedAt: protocol.NewTimestamp(fixedTime().Add(time.Duration(i) * time.Second)), Actor: "m_bootstrap", Sponsor: "m_bootstrap", SourceCommit: strings.Repeat("a", 40), SourceRequest: strings.Repeat("b", 20), ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat(fmt.Sprintf("%x", i), 64), Processes: []records.Process{{Name: "web", CommandForm: "none", Port: 8080}}, Routes: []records.Route{{Name: "default", Host: "demo.example", Path: "/", Process: "web"}}, Vars: map[string]string{}}
		v.SpecDigest, _ = records.VersionSpecDigest(v)
		if err := records.CreateVersion(root, v); err != nil {
			t.Fatal(err)
		}
		d := records.Deployment{Schema: 1, ID: fmt.Sprintf("d_%d", i), App: "a_demo", Version: v.ID, Parent: func() string {
			if i == 1 {
				return ""
			}
			return fmt.Sprintf("d_%d", i-1)
		}(), Actor: "m_bootstrap", Sponsor: "m_bootstrap", CreatedAt: v.CreatedAt, Reason: "deploy", TriggerOperationID: fmt.Sprintf("op_%s", strings.Repeat("a", i))}
		if err := records.CreateDeployment(root, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := records.WriteCurrent(root, "a_demo", "d_3"); err != nil {
		t.Fatal(err)
	}
	list := run(t, "m_bootstrap", request(t, "version.list", "demo", protocol.VersionListArgs{}))
	value, err := protocol.DecodeResult("version.list", list.Result)
	if err != nil || len(value.(protocol.VersionListResult).Versions) != 3 {
		t.Fatalf("version list = %#v, %v", list, err)
	}
	inspect := run(t, "m_bootstrap", request(t, "version.inspect", "demo", protocol.VersionInspectArgs{Version: "v_2"}))
	value, err = protocol.DecodeResult("version.inspect", inspect.Result)
	if err != nil || len(value.(protocol.VersionInspectResult).Version.Processes) != 1 || value.(protocol.VersionInspectResult).Version.Processes[0].Name != "web" {
		t.Fatalf("version inspect = %#v, %v", inspect, err)
	}
	deployments := run(t, "m_bootstrap", request(t, "deployment.list", "demo", protocol.DeploymentListArgs{}))
	value, err = protocol.DecodeResult("deployment.list", deployments.Result)
	if err != nil || value.(protocol.DeploymentListResult).Deployments[2].Parent != "d_2" {
		t.Fatalf("deployment list = %#v, %v", deployments, err)
	}
	missing := run(t, "m_bootstrap", request(t, "version.inspect", "demo", protocol.VersionInspectArgs{Version: "v_99"}))
	if missing.OK || missing.Error.Code != protocol.CodeNotFound {
		t.Fatalf("missing version = %#v", missing)
	}
}

func TestUnknownIdentityUnauthorizedBeforeAppEffect(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	resp := run(t, "m_missing", request(t, "app.create", "demo", protocol.AppCreateArgs{Name: "demo"}))
	if resp.OK || resp.Error.Code != protocol.CodeUnauthorized {
		t.Fatalf("response = %#v", resp)
	}
	if _, err := os.Stat(filepath.Join(root, "apps")); !os.IsNotExist(err) {
		t.Fatalf("authorization created filesystem state, stat err=%v", err)
	}
}

func TestBootstrapWritesKeyAndMember(t *testing.T) {
	pub := fixedEd25519PublicKey()
	blob := sshBlob("ssh-ed25519", pub)
	encoded := base64NoPad(blob)
	for _, tc := range []struct {
		name    string
		comment string
	}{
		{name: "single word comment", comment: "laptop"},
		{name: "comment with spaces", comment: "Franco's laptop key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caseRoot := t.TempDir()
			t.Setenv("SHIP_STORAGE_ROOT", caseRoot)
			keyFile := filepath.Join(t.TempDir(), "authorized_keys")
			old := authorizedKeysFile
			authorizedKeysFile = keyFile
			t.Cleanup(func() { authorizedKeysFile = old })
			var out bytes.Buffer
			line := "ssh-ed25519 " + encoded + " " + tc.comment + "\n"
			if err := Bootstrap("bootstrap", strings.NewReader(line), &out); err != nil {
				t.Fatal(err)
			}
			m, err := records.LoadMember(caseRoot, "m_bootstrap")
			if err != nil || len(m.PublicKeyFingerprints) != 1 {
				t.Fatalf("member = %#v, err=%v", m, err)
			}
			want := "restrict,command=\"ship _gateway m_bootstrap\" ssh-ed25519 " + encoded + "\n"
			got, err := os.ReadFile(keyFile)
			if err != nil || string(got) != want {
				t.Fatalf("authorized_keys = %q, want exact product line %q", got, want)
			}
			if !strings.Contains(out.String(), "member=m_bootstrap") || !strings.Contains(out.String(), m.PublicKeyFingerprints[0]) {
				t.Fatalf("bootstrap confirmation = %q", out.String())
			}
		})
	}

	var out bytes.Buffer
	if err := Bootstrap("other", strings.NewReader("not-a-key\n"), &out); err == nil {
		t.Fatal("malformed public key accepted")
	}
}

func fixedEd25519PublicKey() ed25519.PublicKey {
	seed := [ed25519.SeedSize]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}
	key := ed25519.NewKeyFromSeed(seed[:])
	return key.Public().(ed25519.PublicKey)
}

func owner(id, name string) records.Member {
	return records.Member{Schema: 1, ID: id, Name: name, Role: "owner", CreatedAt: protocol.NewTimestamp(fixedTime()), PublicKeyFingerprints: []string{"SHA256:AA"}}
}

func fixedTime() (t time.Time) { return time.Date(2026, 1, 1, 0, 0, 0, 1, time.UTC) }

func request(t *testing.T, action, app string, args any) []byte {
	t.Helper()
	req, err := client.NewRequest(action, app, args)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func run(t *testing.T, identity string, data []byte) protocol.Response {
	t.Helper()
	var out bytes.Buffer
	if err := Run(identity, bytes.NewReader(data), &out); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestVersionCreateBindsUploadCommitAndIsIdempotent(t *testing.T) {
	root, commit, sourceRequest := versionCreateFixture(t)
	oldRun, oldActive := systemdRun, systemdUnitActive
	t.Cleanup(func() { systemdRun, systemdUnitActive = oldRun, oldActive })
	var launched []string
	systemdRun = func(args ...string) error {
		launched = append(launched, args[4])
		op, err := records.LoadOperationRequest(root, args[4])
		if err != nil || op.Commit != commit || op.SourceRequest != sourceRequest {
			t.Fatalf("operation at launch = %#v, err=%v", op, err)
		}
		if len(launched) == 2 {
			return errors.New("Unit ship-op-" + args[4] + ".service already loaded or has a fragment file")
		}
		return nil
	}
	var activeQueries []string
	systemdUnitActive = func(unit string) bool {
		activeQueries = append(activeQueries, unit)
		return unit == "ship-op-"+launched[0]+".service"
	}
	args := protocol.VersionCreateArgs{Commit: commit, SourceRequest: sourceRequest, Message: "hello"}
	first := run(t, "m_bootstrap", request(t, "version.create", "demo", args))
	if !first.OK || len(launched) != 1 {
		t.Fatalf("first create = %#v, launched=%q", first, launched)
	}
	second := run(t, "m_bootstrap", request(t, "version.create", "demo", args))
	if !second.OK || len(launched) != 2 || len(activeQueries) != 1 {
		t.Fatalf("idempotent create = %#v, launched=%q", second, launched)
	}
	aValue, _ := protocol.DecodeResult("version.create", first.Result)
	bValue, _ := protocol.DecodeResult("version.create", second.Result)
	a := aValue.(protocol.VersionCreateResult)
	b := bValue.(protocol.VersionCreateResult)
	if a.Operation != b.Operation || a.Operation != launched[0] || a.Operation == "op_"+sourceRequest || launched[0] != launched[1] {
		t.Fatalf("operation IDs = %q, %q, launched %q", a.Operation, b.Operation, launched)
	}
	now := time.Now().UTC()
	if err := records.WriteOperationResult(root, records.OperationResult{
		Schema: 1, ID: a.Operation, Action: "version.create", Success: false,
		StartTime: protocol.NewTimestamp(now), EndTime: protocol.NewTimestamp(now.Add(time.Second)), Stage: "build",
		Error: &records.OperationError{Code: "build_failed", Message: "build failed"},
	}); err != nil {
		t.Fatal(err)
	}
	third := run(t, "m_bootstrap", request(t, "version.create", "demo", args))
	if !third.OK || len(launched) != 2 {
		t.Fatalf("terminal retry = %#v, launched=%q", third, launched)
	}
}

func TestVersionCreateRelaunchFailsWhenUnitIsInactive(t *testing.T) {
	_, commit, sourceRequest := versionCreateFixture(t)
	oldRun, oldActive := systemdRun, systemdUnitActive
	t.Cleanup(func() { systemdRun, systemdUnitActive = oldRun, oldActive })
	launches := 0
	systemdRun = func(args ...string) error {
		launches++
		if launches == 1 {
			return nil
		}
		return errors.New("Unit ship-op-" + args[4] + ".service already loaded or has a fragment file")
	}
	systemdUnitActive = func(string) bool { return false }

	args := protocol.VersionCreateArgs{Commit: commit, SourceRequest: sourceRequest}
	first := run(t, "m_bootstrap", request(t, "version.create", "demo", args))
	if !first.OK {
		t.Fatalf("first create = %#v", first)
	}
	second := run(t, "m_bootstrap", request(t, "version.create", "demo", args))
	if second.OK || second.Error == nil || launches != 2 {
		t.Fatalf("inactive relaunch = %#v, launches=%d", second, launches)
	}
}

func TestVersionCreateDoesNotReuseForeignOperationID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		app    string
		commit string
	}{
		{name: "foreign action", action: "deploy", app: "a_demo", commit: ""},
		{name: "foreign App", action: "version.create", app: "a_other", commit: "same"},
		{name: "foreign commit", action: "version.create", app: "a_demo", commit: "different"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, commit, sourceRequest := versionCreateFixture(t)
			occupied := "op_" + sourceRequest
			if err := records.CreateOperationRequest(root, records.OperationRequest{
				Schema: 1, ID: occupied, Action: tc.action, App: tc.app,
				Actor: "m_bootstrap", Sponsor: "m_bootstrap", CreatedAt: protocol.NewTimestamp(fixedTime()),
				Commit: tc.commit, SourceRequest: sourceRequest,
			}); err != nil {
				t.Fatal(err)
			}
			old := systemdRun
			t.Cleanup(func() { systemdRun = old })
			var launched string
			systemdRun = func(args ...string) error {
				launched = args[4]
				return nil
			}

			response := run(t, "m_bootstrap", request(t, "version.create", "demo", protocol.VersionCreateArgs{Commit: commit, SourceRequest: sourceRequest}))
			if !response.OK {
				t.Fatalf("create response = %#v", response)
			}
			value, err := protocol.DecodeResult("version.create", response.Result)
			if err != nil {
				t.Fatal(err)
			}
			operation := value.(protocol.VersionCreateResult).Operation
			if operation == occupied || launched != operation {
				t.Fatalf("reused foreign operation: operation=%q occupied=%q launched=%q", operation, occupied, launched)
			}
			stored, err := records.LoadOperationRequest(root, operation)
			if err != nil || stored.App != "a_demo" || stored.Action != "version.create" || stored.Commit != commit || stored.SourceRequest != sourceRequest {
				t.Fatalf("stored operation = %#v, err=%v", stored, err)
			}
		})
	}
}

func TestVersionCreateRejectsUnknownAndMismatchedSource(t *testing.T) {
	root := t.TempDir()
	setupApp(t, root)
	commit := strings.Repeat("a", 40)
	unknown := run(t, "m_bootstrap", request(t, "version.create", "demo", protocol.VersionCreateArgs{Commit: commit, SourceRequest: strings.Repeat("b", 20)}))
	if unknown.OK || unknown.Error.Code != protocol.CodeNotFound {
		t.Fatalf("unknown source = %#v", unknown)
	}
	root, pushedCommit, sourceRequest := versionCreateFixture(t)
	_ = pushedCommit
	t.Setenv("SHIP_STORAGE_ROOT", root)
	mismatch := run(t, "m_bootstrap", request(t, "version.create", "demo", protocol.VersionCreateArgs{Commit: strings.Repeat("c", 40), SourceRequest: sourceRequest}))
	if mismatch.OK || mismatch.Error.Code != protocol.CodeProtocolViolation {
		t.Fatalf("mismatched source = %#v", mismatch)
	}
}

func setupApp(t *testing.T, root string) {
	t.Helper()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(fixedTime()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
}

func versionCreateFixture(t *testing.T) (root, commit, sourceRequest string) {
	t.Helper()
	root = t.TempDir()
	setupApp(t, root)
	repo, err := version.EnsureAppRepo(root, "a_demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "hooks", "pre-receive")); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := exec.Command("git", "init", "--quiet", scratch).Run(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", scratch, "config", "user.email", "test@example.invalid"}, {"-C", scratch, "config", "user.name", "Ship Test"}} {
		if err := exec.Command("git", args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(scratch, "app.toml"), []byte("app = \"demo\"\nbox = \"proof.example\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", scratch, "add", "app.toml").Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", scratch, "commit", "--quiet", "-m", "test").Run(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", scratch, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	commit = strings.TrimSpace(string(out))
	sourceRequest = strings.Repeat("q", 20)
	ref := version.UploadRefPrefix + sourceRequest
	if output, err := exec.Command("git", "-C", scratch, "push", repo, "HEAD:"+ref).CombinedOutput(); err != nil {
		t.Fatalf("git push: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(repo, "hooks", "pre-receive"), []byte("#!/bin/sh\nexec "+version.ShipBinaryPath+" _pre-receive\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return root, commit, sourceRequest
}

func TestRollbackPersistsRequestBeforeLaunchingOperation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(fixedTime()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	old := systemdRun
	t.Cleanup(func() { systemdRun = old })
	var launched string
	systemdRun = func(args ...string) error {
		if len(args) != 5 || args[1] != "--property=KillMode=process" {
			t.Fatalf("systemd-run args = %#v", args)
		}
		launched = args[4]
		op, err := records.LoadOperationRequest(root, launched)
		if err != nil || op.Action != "rollback" {
			t.Fatalf("rollback request at launch = %#v, %v", op, err)
		}
		return nil
	}
	resp := run(t, "m_bootstrap", request(t, "rollback", "demo", protocol.RollbackArgs{}))
	value, _ := protocol.DecodeResult("rollback", resp.Result)
	if !resp.OK || value.(protocol.RollbackResult).Operation != launched {
		t.Fatalf("rollback response = %#v", resp)
	}
}

func TestOperationInspectActiveTerminalAndUnknown(t *testing.T) {
	root, commit, sourceRequest := versionCreateFixture(t)
	old := systemdRun
	t.Cleanup(func() { systemdRun = old })
	var operation string
	systemdRun = func(args ...string) error { operation = args[4]; return nil }
	active := run(t, "m_bootstrap", request(t, "version.create", "demo", protocol.VersionCreateArgs{Commit: commit, SourceRequest: sourceRequest}))
	if !active.OK {
		t.Fatalf("create response = %#v", active)
	}
	inspected := run(t, "m_bootstrap", request(t, "operation.inspect", "", protocol.OperationInspectArgs{Operation: operation}))
	value, _ := protocol.DecodeResult("operation.inspect", inspected.Result)
	activeResult := value.(protocol.OperationInspectResult)
	if !inspected.OK || !activeResult.Active || activeResult.Action != "version.create" {
		t.Fatalf("active inspect = %#v", inspected)
	}
	now := time.Now().UTC()
	if err := records.WriteOperationResult(root, records.OperationResult{Schema: 1, ID: operation, Action: "version.create", Success: false, StartTime: protocol.NewTimestamp(now), EndTime: protocol.NewTimestamp(now.Add(time.Second)), Stage: "build", Error: &records.OperationError{Code: "build_failed", Message: "build failed"}}); err != nil {
		t.Fatal(err)
	}
	terminal := run(t, "m_bootstrap", request(t, "operation.inspect", "", protocol.OperationInspectArgs{Operation: operation}))
	value, _ = protocol.DecodeResult("operation.inspect", terminal.Result)
	terminalResult := value.(protocol.OperationInspectResult)
	if !terminal.OK || terminalResult.Active || terminalResult.Stage != "build" || terminalResult.Success == nil || *terminalResult.Success {
		t.Fatalf("terminal inspect = %#v", terminal)
	}
	unknown := run(t, "m_bootstrap", request(t, "operation.inspect", "", protocol.OperationInspectArgs{Operation: "op_aaaaaaaa"}))
	if unknown.OK || unknown.Error.Code != protocol.CodeNotFound {
		t.Fatalf("unknown inspect = %#v", unknown)
	}
}

func sshBlob(typ string, key []byte) []byte {
	b := make([]byte, 4+len(typ)+4+len(key))
	binary.BigEndian.PutUint32(b, uint32(len(typ)))
	copy(b[4:], typ)
	binary.BigEndian.PutUint32(b[4+len(typ):], uint32(len(key)))
	copy(b[8+len(typ):], key)
	return b
}

func base64NoPad(b []byte) string { return base64.RawStdEncoding.EncodeToString(b) }
