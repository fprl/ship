package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"ship/internal/client"
)

func TestRunMapsUsageAndEnvelopeErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"app", "create", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 2 {
		t.Fatalf("missing connection settings exit code = %d, stderr = %q", code, errOut.String())
	}
	if errOut.Len() == 0 {
		t.Fatal("missing-settings usage error was not rendered")
	}

	path := fakeSSH(t, `{"protocol":1,"request_id":"r","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.inspect"}}}`)
	old := client.SSHCommandPath
	client.SSHCommandPath = path
	t.Cleanup(func() { client.SSHCommandPath = old })
	t.Setenv("SHIP_TARGET", "root@example")
	t.Setenv("SHIP_KNOWN_HOSTS", "known_hosts")
	t.Setenv("SHIP_IDENTITY", "identity")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"app", "inspect", "--json", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 1 {
		t.Fatalf("envelope exit code = %d, stderr = %q", code, errOut.String())
	}
	if want := `{"protocol":1,"request_id":"r","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.inspect"}}}` + "\n"; out.String() != want {
		t.Fatalf("json output = %q, want %q", out.String(), want)
	}
}

func TestRunResolvesConnectionFlagsFromEnvironment(t *testing.T) {
	path := fakeSSH(t, `{"protocol":1,"request_id":"r","ok":true,"result":{"action":"app.inspect","status":"ok"}}`)
	old := client.SSHCommandPath
	client.SSHCommandPath = path
	t.Cleanup(func() { client.SSHCommandPath = old })
	t.Setenv("SHIP_TARGET", "root@example")
	t.Setenv("SHIP_KNOWN_HOSTS", "known_hosts")
	t.Setenv("SHIP_IDENTITY", "identity")
	var out, errOut bytes.Buffer
	if code := run([]string{"app", "inspect", "--json", "demo"}, bytes.NewReader(nil), &out, &errOut); code != 0 {
		t.Fatalf("environment-configured command exit code = %d, stderr = %q", code, errOut.String())
	}
	if out.Len() == 0 {
		t.Fatal("environment-configured command produced no output")
	}
}

func fakeSSH(t *testing.T, response string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '" + response + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
