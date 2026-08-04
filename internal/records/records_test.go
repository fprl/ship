package records

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func testTime() time.Time { return time.Date(2026, 8, 4, 12, 0, 0, 123456789, time.UTC) }

func testMember() Member {
	return Member{Schema: 1, ID: "m_alice", Name: "alice", Role: "owner", CreatedAt: testTime(), PublicKeyFingerprints: []string{"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}
}

func testApp() App {
	return App{Schema: 1, ID: "a_shop", Name: "shop", CreatedAt: testTime(), Creator: "m_alice", Sponsor: "m_alice"}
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
