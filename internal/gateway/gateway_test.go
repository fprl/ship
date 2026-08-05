package gateway

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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
		v := records.Version{Schema: 1, ID: fmt.Sprintf("v_%d", i), App: "a_demo", CreatedAt: protocol.NewTimestamp(fixedTime().Add(time.Duration(i) * time.Second)), Actor: "m_bootstrap", Sponsor: "m_bootstrap", SourceTree: strings.Repeat("a", 40), ClientVersion: "test", ImageDigest: "sha256:" + strings.Repeat(fmt.Sprintf("%x", i), 64), Processes: []records.Process{{Name: "web", CommandForm: "none", Port: 8080}}, Routes: []records.Route{{Name: "default", Host: "demo.example", Path: "/", Process: "web"}}, Vars: map[string]string{}}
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

func TestSourceNegotiateBatchesAgainstBareStore(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "source", "objects")
	if err := os.MkdirAll(filepath.Dir(store), 0700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "init", "--bare", "--quiet", store).Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "--git-dir="+store, "hash-object", "-w", "--stdin")
	cmd.Stdin = strings.NewReader("present")
	present, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	presentID := strings.TrimSpace(string(present))
	missingID := strings.Repeat("a", 40)
	resp := run(t, "m_bootstrap", request(t, "source.negotiate", "demo", protocol.SourceNegotiateArgs{Objects: []string{presentID, missingID, presentID}}))
	value, _ := protocol.DecodeResult("source.negotiate", resp.Result)
	if !resp.OK || len(value.(protocol.SourceNegotiateResult).Missing) != 1 || value.(protocol.SourceNegotiateResult).Missing[0] != missingID {
		t.Fatalf("negotiate response = %#v", resp)
	}
	info, err := os.Stat(store)
	if err != nil {
		t.Fatalf("object store stat: %v", err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("object store mode = %v", info.Mode().Perm())
	}
}

func TestVersionCreatePersistsRequestBeforeLaunchAndStagesExactBody(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SHIP_STORAGE_ROOT", root)
	if err := records.CreateMember(root, owner("m_bootstrap", "bootstrap")); err != nil {
		t.Fatal(err)
	}
	if err := records.CreateApp(root, records.App{Schema: 1, ID: "a_demo", Name: "demo", CreatedAt: protocol.NewTimestamp(fixedTime()), Creator: "m_bootstrap", Sponsor: "m_bootstrap"}); err != nil {
		t.Fatal(err)
	}
	body := []byte("pack bytes are staged exactly")
	old := systemdRun
	t.Cleanup(func() { systemdRun = old })
	var launched string
	systemdRun = func(args ...string) error {
		if len(args) != 5 || !strings.HasPrefix(args[0], "--unit=ship-op-op_") || !strings.HasSuffix(args[0], ".service") || args[1] != "--property=KillMode=process" || args[2] != "/usr/local/bin/ship" || args[3] != "_operation-run" {
			t.Fatalf("systemd-run args = %#v", args)
		}
		launched = args[4]
		r, err := records.LoadOperationRequest(root, launched)
		if err != nil || r.App != "a_demo" {
			t.Fatalf("request was not persisted before launch: %#v, %v", r, err)
		}
		got, err := os.ReadFile(filepath.Join(root, "operations", launched, "staging.pack"))
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("staging during launch = %q, err=%v", got, err)
		}
		return nil
	}
	resp := run(t, "m_bootstrap", bodyRequest(t, "version.create", "demo", protocol.VersionCreateArgs{Tree: strings.Repeat("b", 40)}, body))
	value, _ := protocol.DecodeResult("version.create", resp.Result)
	if !resp.OK || value.(protocol.VersionCreateResult).Operation != launched {
		t.Fatalf("version.create response = %#v", resp)
	}
	got, err := os.ReadFile(filepath.Join(root, "operations", launched, "staging.pack"))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("staging after launch = %q, err=%v", got, err)
	}
}

func TestVersionCreateZeroBodyDoesNotCreateStagingFile(t *testing.T) {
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
	var operation string
	systemdRun = func(args ...string) error { operation = args[4]; return nil }
	resp := run(t, "m_bootstrap", bodyRequest(t, "version.create", "demo", protocol.VersionCreateArgs{Tree: strings.Repeat("c", 40)}, nil))
	if !resp.OK {
		t.Fatalf("version.create response = %#v", resp)
	}
	if operation == "" {
		t.Fatal("systemd runner was not called")
	}
	if _, err := os.Stat(filepath.Join(root, "operations", operation, "staging.pack")); !os.IsNotExist(err) {
		t.Fatalf("zero body staging stat err = %v", err)
	}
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
		if err != nil || op.Action != "rollback" || op.Tree != "" {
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
	var operation string
	systemdRun = func(args ...string) error { operation = args[4]; return nil }
	active := run(t, "m_bootstrap", bodyRequest(t, "version.create", "demo", protocol.VersionCreateArgs{Tree: strings.Repeat("d", 40)}, nil))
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

func bodyRequest(t *testing.T, action, app string, args any, body []byte) []byte {
	t.Helper()
	req, err := client.NewRequest(action, app, args)
	if err != nil {
		t.Fatal(err)
	}
	if action == "version.create" {
		req.BodyKind = "git-pack"
	}
	req.BodyBytes = int64(len(body))
	digest := sha256.Sum256(body)
	req.BodySHA256 = hex.EncodeToString(digest[:])
	header, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return append(append(header, '\n'), body...)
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
