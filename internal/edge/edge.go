// Package edge compiles and activates Ship's complete Caddy HTTP projection.
// Callers must hold records.WithEdgeLock around reading committed currents,
// compiling, and activating. This package deliberately acquires no lock.
package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"ship/internal/records"
)

var (
	ErrIndistinguishableRoutes = errors.New("indistinguishable routes")
	ErrActivation              = errors.New("caddy activation failed")
)

// RouteInput is the canonical resolved Version route shape.
type RouteInput = records.Route

// AppInput is the committed App state plus observed process ports.
type AppInput struct {
	AppID        string
	DeploymentID string
	VersionID    string
	Routes       []RouteInput
	ProcessPorts map[string]int
}

type compiledProjection struct {
	Servers map[string]compiledServer `json:"servers"`
}
type compiledServer struct {
	Listen []string        `json:"listen"`
	Routes []compiledRoute `json:"routes"`
}
type compiledRoute struct {
	ID     string         `json:"@id"`
	Match  []routeMatch   `json:"match"`
	Handle []proxyHandler `json:"handle"`
}
type routeMatch struct {
	Host []string `json:"host"`
	Path []string `json:"path"`
}
type proxyHandler struct {
	Handler   string     `json:"handler"`
	Upstreams []upstream `json:"upstreams"`
}
type upstream struct {
	Dial string `json:"dial"`
}

type routeRef struct {
	app   AppInput
	route RouteInput
}

func CompileProjection(inputs []AppInput) ([]byte, error) {
	refs := make([]routeRef, 0)
	seen := make(map[string]struct{})
	for _, app := range inputs {
		if app.AppID == "" || app.DeploymentID == "" || app.VersionID == "" {
			return nil, errors.New("incomplete App projection input")
		}
		for _, route := range app.Routes {
			port, ok := app.ProcessPorts[route.Process]
			if !ok || port < 1 || port > 65535 {
				return nil, fmt.Errorf("missing or invalid port for process %q", route.Process)
			}
			key := route.Host + "\x00" + route.Path
			if _, exists := seen[key]; exists {
				return nil, fmt.Errorf("%w: host %q path %q", ErrIndistinguishableRoutes, route.Host, route.Path)
			}
			seen[key] = struct{}{}
			refs = append(refs, routeRef{app, route})
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if len(refs[i].route.Path) != len(refs[j].route.Path) {
			return len(refs[i].route.Path) > len(refs[j].route.Path)
		}
		if refs[i].route.Name != refs[j].route.Name {
			return refs[i].route.Name < refs[j].route.Name
		}
		if refs[i].route.Host != refs[j].route.Host {
			return refs[i].route.Host < refs[j].route.Host
		}
		return refs[i].app.AppID < refs[j].app.AppID
	})
	routes := make([]compiledRoute, 0, len(refs))
	for _, ref := range refs {
		port := ref.app.ProcessPorts[ref.route.Process]
		routes = append(routes, compiledRoute{
			ID:     "ship/" + strings.Join([]string{ref.app.AppID, ref.app.DeploymentID, ref.app.VersionID, ref.route.Name, ref.route.Process}, "/"),
			Match:  []routeMatch{{Host: []string{ref.route.Host}, Path: []string{pathPrefix(ref.route.Path)}}},
			Handle: []proxyHandler{{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: fmt.Sprintf("127.0.0.1:%d", port)}}}},
		})
	}
	return json.Marshal(compiledProjection{Servers: map[string]compiledServer{"srv0": {Listen: []string{":80", ":443"}, Routes: routes}}})
}

func pathPrefix(path string) string {
	if path == "/" {
		return "/*"
	}
	return strings.TrimSuffix(path, "*") + "*"
}

// ActivationError reports a non-2xx Caddy response and retains its body tail.
type ActivationError struct {
	StatusCode int
	BodyTail   string
}

func (e *ActivationError) Error() string {
	return fmt.Sprintf("%v: HTTP %d: %s", ErrActivation, e.StatusCode, e.BodyTail)
}
func (e *ActivationError) Is(target error) bool { return target == ErrActivation }

func Activate(socketPath string, projection []byte) error {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	req, err := http.NewRequest(http.MethodPost, "http://localhost/config/apps/http", bytes.NewReader(projection))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrActivation, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrActivation, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) > 4096 {
		body = body[len(body)-4096:]
	}
	return &ActivationError{StatusCode: resp.StatusCode, BodyTail: string(body)}
}
