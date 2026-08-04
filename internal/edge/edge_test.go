package edge

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testProjectionInput() []AppInput {
	return []AppInput{{AppID: "a_shop", DeploymentID: "d_2", VersionID: "v_4", ProcessPorts: map[string]int{"web": 43123}, Routes: []RouteInput{
		{Name: "root", Host: "shop.example.com", Path: "/", Process: "web"},
		{Name: "api", Host: "shop.example.com", Path: "/api", Process: "web"},
	}}}
}

func TestCompileProjectionDeterminismOrderingAndID(t *testing.T) {
	a, err := CompileProjection(testProjectionInput())
	if err != nil {
		t.Fatal(err)
	}
	b, err := CompileProjection([]AppInput{{AppID: "a_shop", DeploymentID: "d_2", VersionID: "v_4", ProcessPorts: map[string]int{"web": 43123}, Routes: []RouteInput{
		{Name: "api", Host: "shop.example.com", Path: "/api", Process: "web"},
		{Name: "root", Host: "shop.example.com", Path: "/", Process: "web"},
	}}})
	if err != nil || string(a) != string(b) {
		t.Fatalf("projection is not deterministic: %s / %s, %v", a, b, err)
	}
	apiIndex := strings.Index(string(a), `"@id":"ship/a_shop/d_2/v_4/api/web"`)
	rootIndex := strings.Index(string(a), `"@id":"ship/a_shop/d_2/v_4/root/web"`)
	if apiIndex < 0 || rootIndex < 0 || apiIndex > rootIndex {
		t.Fatalf("route order or ID wrong: %s", a)
	}
	if !strings.Contains(string(a), `"listen":[":80",":443"]`) || !strings.Contains(string(a), `"path":["/api*"]`) {
		t.Fatalf("projection shape wrong: %s", a)
	}
}

func TestCompileProjectionTieBreakAndIndistinguishableRefusal(t *testing.T) {
	in := testProjectionInput()
	in[0].Routes = []RouteInput{{Name: "z", Host: "x.example", Path: "/same", Process: "web"}, {Name: "a", Host: "y.example", Path: "/same", Process: "web"}}
	out, err := CompileProjection(in)
	if err != nil || strings.Index(string(out), `"@id":"ship/a_shop/d_2/v_4/a/web"`) > strings.Index(string(out), `"@id":"ship/a_shop/d_2/v_4/z/web"`) {
		t.Fatalf("tie-break failed: %s, %v", out, err)
	}
	in[0].Routes = append(in[0].Routes, RouteInput{Name: "other", Host: "x.example", Path: "/same", Process: "web"})
	if _, err := CompileProjection(in); !errors.Is(err, ErrIndistinguishableRoutes) {
		t.Fatalf("indistinguishable routes = %v", err)
	}
}

func TestActivateUnixSocketAndErrorMapping(t *testing.T) {
	socket := filepath.Join("/tmp", "ship-edge-test.sock")
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var gotMethod, gotPath, gotBody string
	status := http.StatusBadRequest
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(status)
		_, _ = w.Write([]byte("bad candidate"))
	})}
	go server.Serve(listener)
	err = Activate(socket, []byte(`{"apps":{"http":{}}}`))
	if !errors.Is(err, ErrActivation) || !strings.Contains(err.Error(), "bad candidate") {
		t.Fatalf("activation error = %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/config/apps/http" || gotBody != `{"apps":{"http":{}}}` {
		t.Fatalf("request = %s %s %q", gotMethod, gotPath, gotBody)
	}
	status = http.StatusInternalServerError
	if err := Activate(socket, []byte(`{"apps":{"http":{}}}`)); !errors.Is(err, ErrActivation) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("server error mapping = %v", err)
	}
	server.Close()
	_ = os.Remove(socket)
}
