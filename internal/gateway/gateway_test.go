package gateway

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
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
	if !resp.OK || resp.Result.ID != "a_demo" {
		t.Fatalf("create response = %#v", resp)
	}
	a, err := records.LoadApp(root, "demo")
	if err != nil || a.Creator != "m_bootstrap" || a.Sponsor != "m_bootstrap" {
		t.Fatalf("stored App = %#v, err=%v", a, err)
	}
	inspect := run(t, "m_bootstrap", request(t, "app.inspect", "demo", protocol.AppInspectArgs{Name: "demo"}))
	if !inspect.OK || inspect.Result.ID != a.ID || !inspect.Result.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("inspect response = %#v, stored=%#v", inspect, a)
	}
	duplicate := run(t, "m_bootstrap", create)
	if duplicate.OK || duplicate.Error.Code != protocol.CodeAlreadyExists {
		t.Fatalf("duplicate response = %#v", duplicate)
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
	return records.Member{Schema: 1, ID: id, Name: name, Role: "owner", CreatedAt: fixedTime(), PublicKeyFingerprints: []string{"SHA256:AA"}}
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

func sshBlob(typ string, key []byte) []byte {
	b := make([]byte, 4+len(typ)+4+len(key))
	binary.BigEndian.PutUint32(b, uint32(len(typ)))
	copy(b[4:], typ)
	binary.BigEndian.PutUint32(b[4+len(typ):], uint32(len(key)))
	copy(b[8+len(typ):], key)
	return b
}

func base64NoPad(b []byte) string { return base64.RawStdEncoding.EncodeToString(b) }
