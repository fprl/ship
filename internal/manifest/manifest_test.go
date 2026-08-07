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
	if m.App != "shop" || m.Box == "" || len(m.Processes) != 1 || m.Processes[0].Name != "web" || m.Processes[0].Command.Kind != CommandImageDefault || !m.Processes[0].Preview || len(m.Routes) != 1 || m.Routes[0] != (Route{Name: "web", Host: "shop.push.romanolosada.com", Path: "/", Process: "web"}) {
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

func TestParseAppManifestBindings(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app = "shop"
box = "box.example.com"
[bindings]
DB = "shop-db"
FILES = "shop-files"
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Bindings) != 2 || m.Bindings["DB"] != "shop-db" || m.Bindings["FILES"] != "shop-files" {
		t.Fatalf("bindings = %#v", m.Bindings)
	}
}

func TestParseAppManifestBindingRefusals(t *testing.T) {
	tests := map[string]struct {
		data    string
		field   string
		message string
		code    FieldErrorCode
	}{
		"unknown key": {data: `app="a"
box="box.example.com"
[bindings]
DB = { resource = "db" }`, field: "bindings.DB.resource", message: "unknown field", code: FieldErrorUnknownKey},
		"invalid environment name": {data: `app="a"
box="box.example.com"
[bindings]
bad-name="db"`, field: "bindings.bad-name", message: "invalid environment name", code: FieldErrorInvalidName},
		"vars collision": {data: `app="a"
box="box.example.com"
[vars]
DB="url"
[bindings]
DB="db"`, field: "bindings.DB", message: "collides with a variable of the same name", code: FieldErrorCollision},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAppManifest([]byte(test.data))
			validation, ok := err.(*ValidationError)
			if !ok {
				t.Fatalf("error = %v", err)
			}
			for _, field := range validation.Errors {
				if field.Field == test.field {
					if field.Message != test.message || field.Code != test.code {
						t.Fatalf("field error = %#v, want message %q and code %q", field, test.message, test.code)
					}
					return
				}
			}
			t.Fatalf("missing field error %q in %#v", test.field, validation.Errors)
		})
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
http = "/healthz"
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
	for _, want := range []string{"webhook", "version_urls", "unknown", "vars.BAD-NAME", "vars.SECRET"} {
		if !strings.Contains(got, want) {
			t.Errorf("error %q missing %q", got, want)
		}
	}
	if len(ve.Errors) < 5 {
		t.Fatalf("got %d errors, want every independent error: %#v", len(ve.Errors), ve.Errors)
	}
}

func TestParseAppManifestUnknownAndNamedRefusals(t *testing.T) {
	for name, data := range map[string]string{
		"unknown process field": `app="a"
box="b"
[processes]
web={wat=true}`,
		"secret": `app="a"
box="b"
[vars]
TOKEN="@secret"`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAppManifest([]byte(data))
			if err == nil || !strings.Contains(err.Error(), map[string]string{"unknown process field": "unknown field", "secret": "@secret"}[name]) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestParseAppManifestThreeProcesses(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app = "shop"
box = "box.example.com"
[processes.web]
port = 8080
[processes.web.healthcheck]
http = "/up"
[processes.api]
command = ["api", "--http"]
port = 3001
[processes.api.healthcheck]
http = "/healthz"
[processes.worker]
command = "worker"
[processes.worker.healthcheck]
command = ["worker-health", "--once"]
[routes.web]
process = "web"
hosts = ["shop.box.example.com"]
paths = ["/"]
[routes.api]
process = "api"
hosts = ["shop.box.example.com"]
paths = ["/api"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Processes) != 3 || m.Processes[0].Name != "api" || m.Processes[1].Name != "web" || m.Processes[2].Name != "worker" {
		t.Fatalf("process order = %#v", m.Processes)
	}
	web, api, worker := m.Processes[1], m.Processes[0], m.Processes[2]
	if !web.Preview || !api.Preview || worker.Preview || web.Healthcheck.HTTP != "/up" || api.Healthcheck.HTTP != "/healthz" {
		t.Fatalf("preview/HTTP healthchecks = %#v", m.Processes)
	}
	if worker.Healthcheck == nil || worker.Healthcheck.Command == nil || worker.Healthcheck.Command.Kind != CommandExec || len(worker.Healthcheck.Command.Args) != 2 {
		t.Fatalf("worker healthcheck = %#v", worker.Healthcheck)
	}
	if len(m.Routes) != 2 || m.Routes[0] != (Route{Name: "api", Host: "shop.box.example.com", Path: "/api", Process: "api"}) || m.Routes[1] != (Route{Name: "web", Host: "shop.box.example.com", Path: "/", Process: "web"}) {
		t.Fatalf("routes = %#v", m.Routes)
	}
}

func TestParseAppManifestPreviewDefaultsAndOverrides(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app = "shop"
box = "box.example.com"
[processes.web]
preview = false
[processes.worker]
preview = true
[routes.home]
process = "web"
hosts = ["shop.box.example.com"]
paths = ["/"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Processes[0].Name != "web" || m.Processes[0].Preview || m.Processes[1].Name != "worker" || !m.Processes[1].Preview {
		t.Fatalf("preview values = %#v", m.Processes)
	}
}

func TestParseAppManifestRouteExpansionIsDeterministic(t *testing.T) {
	first, err := ParseAppManifest([]byte(`app = "shop"
box = "box.example.com"
[processes.web]
port = 8080
[routes.front]
process = "web"
hosts = ["www.shop.box.example.com", "shop.box.example.com"]
paths = ["/z", "/"]
`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := ParseAppManifest([]byte(`app = "shop"
box = "box.example.com"
[processes.web]
port = 8080
[routes.front]
process = "web"
hosts = ["shop.box.example.com", "www.shop.box.example.com"]
paths = ["/", "/z"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Routes) != 4 || len(second.Routes) != 4 {
		t.Fatalf("expanded routes = %#v / %#v", first.Routes, second.Routes)
	}
	for i := range first.Routes {
		if first.Routes[i] != second.Routes[i] || first.Routes[i].Name != "front-"+string(rune('1'+i)) {
			t.Fatalf("routes[%d] = %#v / %#v", i, first.Routes, second.Routes)
		}
	}
}

func TestParseAppManifestRejectsIndistinguishableRoutes(t *testing.T) {
	tests := map[string]string{
		"direct overlap": `app="shop"
box="box.example.com"
[routes.front]
process="web"
hosts=["shop.box.example.com"]
paths=["/"]
[routes.back]
process="web"
hosts=["shop.box.example.com"]
paths=["/"]`,
		"expanded overlap": `app="shop"
box="box.example.com"
[routes.front]
process="web"
hosts=["shop.box.example.com", "www.shop.box.example.com"]
paths=["/"]
[routes.back]
process="web"
hosts=["shop.box.example.com"]
paths=["/", "/api"]`,
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAppManifest([]byte(data))
			if err == nil || !strings.Contains(err.Error(), "front") || !strings.Contains(err.Error(), "back") {
				t.Fatalf("error = %v, want both route names", err)
			}
		})
	}
}

func TestParseAppManifestAcceptsSyntacticallyValidForeignRouteHost(t *testing.T) {
	m, err := ParseAppManifest([]byte(`app="a"
box="ship-proof"
[routes.foreign]
process="web"
hosts=["WWW.Foreign.Example."]
paths=["/"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Routes) != 1 || m.Routes[0].Host != "www.foreign.example" {
		t.Fatalf("routes = %#v", m.Routes)
	}
}

func TestParseAppManifestNamedRefusals(t *testing.T) {
	tests := map[string]string{
		"duplicate names": `app="a"
box="box.example.com"
[processes.web]
port=8080
[routes.front]
process="web"
hosts=["a.box.example.com"]
paths=["/"]
[routes.front]
process="web"
hosts=["a.box.example.com"]
paths=["/api"]`,
		"both healthchecks": `app="a"
box="box.example.com"
[processes.web]
port=8080
[processes.web.healthcheck]
http="/"
command="check"`,
		"portless non-routed HTTP healthcheck": `app="a"
box="box.example.com"
[processes.worker.healthcheck]
http="/healthz"
[routes]
`,
		"absent process": `app="a"
box="box.example.com"
[routes.missing]
process="api"
hosts=["a.box.example.com"]
paths=["/"]`,
		"bad path": `app="a"
box="box.example.com"
[routes.bad]
process="web"
hosts=["a.box.example.com"]
paths=["health"]`,
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAppManifest([]byte(data))
			if err == nil {
				t.Fatal("accepted invalid manifest")
			}
			for _, want := range map[string][]string{
				"duplicate names":                      {"duplicate semantic name"},
				"both healthchecks":                    {"mutually exclusive"},
				"portless non-routed HTTP healthcheck": {"requires a routed process or a declared port"},
				"absent process":                       {"process does not exist"},
				"bad path":                             {"beginning with /"},
			}[name] {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q missing %q", err, want)
				}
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
