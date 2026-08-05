package manifest

import (
	"strings"
	"testing"
	"time"
)

func TestParseAppManifestMinimal(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app = "shop"
box = "push.romanolosada.com"
`))
	if err != nil {
		t.Fatal(err)
	}
	if m.App != "shop" || m.Box == "" || len(m.Processes) != 1 || m.Processes[0].Name != "web" || m.Processes[0].Command.Kind != CommandImageDefault {
		t.Fatalf("manifest = %#v", m)
	}
}

func TestParseAppManifestExplicitProcess(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app = "shop"
box = "push.romanolosada.com"
[processes.web]
command = ["server", "--http"]
port = 8080
[processes.web.limits]
memory = "512m"
cpu = 0.5
[processes.web.healthcheck]
http = "/healthz"
[vars]
LOG_LEVEL = "info"
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Processes) != 1 || m.Processes[0].Command.Kind != CommandExec || len(m.Processes[0].Command.Args) != 2 || *m.Processes[0].Port != 8080 || m.Processes[0].Limits.CPU != .5 || m.Processes[0].Limits.Memory != "512m" || m.Processes[0].Healthcheck.HTTP != "/healthz" || m.Vars["LOG_LEVEL"] != "info" {
		t.Fatalf("manifest = %#v", m)
	}
}

func TestParseAppManifestRefusalsAndMultiError(t *testing.T) {
	data := []byte(`app = "shop"
box = "box.example.com"
webhook = "https://example.invalid"
version_urls = { access = "public" }
routes = {}
bindings = {}
unknown = true
[processes.web]
preview = true
[processes.api]
[processes.web.healthcheck]
command = "check"
[vars]
BAD-NAME = "x"
SECRET = "@secret"
`)
	_, err := ParseAppManifest(data)
	if err == nil {
		t.Fatal("accepted invalid manifest")
	}
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("error = %T %v", err, err)
	}
	got := ve.Error()
	for _, want := range []string{"webhook", "version_urls", "routes", "bindings", "unknown", "processes", "preview", "healthcheck.command", "vars.BAD-NAME", "vars.SECRET"} {
		if !strings.Contains(got, want) {
			t.Errorf("error %q missing %q", got, want)
		}
	}
	if len(ve.Errors) < 10 {
		t.Fatalf("got %d errors, want every independent error: %#v", len(ve.Errors), ve.Errors)
	}
}

func TestParseAppManifestUnknownAndNamedRefusals(t *testing.T) {
	for name, data := range map[string]string{
		"unknown process field": `app="a"
box="b"
[processes]
web={wat=true}`,
		"healthcheck command": `app="a"
box="b"
[processes.web.healthcheck]
command="x"`,
		"preview": `app="a"
box="b"
[processes.web]
preview=true`,
		"secret": `app="a"
box="b"
[vars]
TOKEN="@secret"`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAppManifest([]byte(data))
			if err == nil || !strings.Contains(err.Error(), map[string]string{"unknown process field": "unknown field", "healthcheck command": "unsupported", "preview": "unsupported", "secret": "@secret"}[name]) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestParseBoxConfig(t *testing.T) {
	c, err := ParseBoxConfig([]byte(`domain = "Push.Romanolosada.Com."
storage_root = "/srv/ship"
[default_limits]
memory = "1g"
cpu = 2
[edge]
admin_socket = "/run/caddy.sock"
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.StorageRoot != "/srv/ship" || c.AdminSocket != "/run/caddy.sock" || c.Domain != "push.romanolosada.com" || c.DefaultLimits.Memory != "1g" || c.DefaultLimits.CPU != 2 || c.RetentionVersions != 10 || c.RetentionParentsFor != 24*time.Hour {
		t.Fatalf("config = %#v", c)
	}
	c, err = ParseBoxConfig([]byte(`domain = "push.romanolosada.com"
`))
	if err != nil || c.StorageRoot != "/var/lib/ship" || c.AdminSocket != "/run/caddy/admin.sock" || c.RetentionVersions != 10 || c.RetentionParentsFor != 24*time.Hour {
		t.Fatalf("defaults = %#v, err=%v", c, err)
	}
}

func TestParseBoxConfigRefusals(t *testing.T) {
	_, err := ParseBoxConfig([]byte(`domain="box.example.com"
webhook="x"
[backup]
destination="x"
[edge]
wat=true
`))
	if err == nil {
		t.Fatal("accepted unsupported box config")
	}
	for _, want := range []string{"webhook", "backup", "edge.wat"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestParseBoxConfigRetention(t *testing.T) {
	c, err := ParseBoxConfig([]byte(`domain="box.example.com"
[retention]
versions = 3
parents_for = "48h"
`))
	if err != nil || c.RetentionVersions != 3 || c.RetentionParentsFor != 48*time.Hour {
		t.Fatalf("config = %#v, err=%v", c, err)
	}
	for name, data := range map[string]string{
		"invalid duration": `domain="box.example.com"
[retention]
parents_for="yesterday"`,
		"invalid count": `domain="box.example.com"
[retention]
versions=0`,
		"unknown field": `domain="box.example.com"
[retention]
wat=true`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseBoxConfig([]byte(data)); err == nil {
				t.Fatal("accepted invalid retention config")
			}
		})
	}
}
