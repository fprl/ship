// Package version implements the box-side Version operation.
package version

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
)

const (
	buildDeadline    = 10 * time.Minute
	defaultBoxConfig = "/etc/ship/box.toml"
	clientVersion    = "ship/0.0-slice"
)

var imageDigestRE = regexp.MustCompile(`^(?:sha256:)?[0-9a-fA-F]{64}$`)

// PodmanRun is replaceable by unit tests. The runner receives one complete
// Podman invocation and returns its stdout. The built image ID is deliberately
// retained as an immutable OCI digest, not converted into a mutable tag.
var PodmanRun = defaultPodmanRun

// SyncRun is replaceable by unit tests. The runner receives one complete sync
// invocation and returns its stdout.
var SyncRun = defaultSyncRun

// GitRun is replaceable by unit tests for stage-specific failures. The normal
// implementation always uses the system Git plumbing against the bare store.
var GitRun = defaultGitRun

type stageError struct {
	stage string
	err   error
}

// RouteHostNotGrantedError reports repository route hosts outside the box
// domain's automatic grant boundary.
type RouteHostNotGrantedError struct {
	Hosts  []string
	Domain string
}

func (e *RouteHostNotGrantedError) Error() string {
	return fmt.Sprintf("route hosts are not granted by box domain %q: %s", e.Domain, strings.Join(e.Hosts, ", "))
}

func (e *stageError) Error() string { return e.stage + ": " + e.err.Error() }
func (e *stageError) Unwrap() error { return e.err }

type operationPayload struct {
	versionID   string
	imageDigest string
}

// RunOperation is the sole implementation path for Version creation after a
// transient unit has been accepted by systemd.
func RunOperation(operationID string) error {
	root := storageRoot()
	start := time.Now().UTC()
	req, err := records.LoadOperationRequest(root, operationID)
	if err != nil {
		return writeFailure(root, operationID, "version.create", start, "unpack", "operation request could not be loaded", err)
	}

	payload, runErr := execute(root, operationID, req)
	if runErr != nil {
		var staged *stageError
		stage := "unpack"
		if errors.As(runErr, &staged) {
			stage = staged.stage
		}
		return writeFailure(root, operationID, req.Action, start, stage, stage+" failed", runErr)
	}
	result := records.OperationResult{
		Schema: 1, ID: operationID, Action: req.Action, Success: true,
		StartTime: protocol.NewTimestamp(start), EndTime: protocol.NewTimestamp(time.Now().UTC()), Stage: "publish",
		Payload: records.OperationPayload{VersionID: payload.versionID, ImageDigest: payload.imageDigest},
	}
	if err := records.WriteOperationResult(root, result); err != nil {
		return fmt.Errorf("write operation success result: %w", err)
	}
	return nil
}

func execute(root, operationID string, req records.OperationRequest) (operationPayload, error) {
	if req.Action != "version.create" {
		return operationPayload{}, &stageError{stage: "unpack", err: errors.New("unsupported operation action")}
	}
	// The source is already in the App's repository: the client pushed it and
	// the gateway bound this operation to that exact commit before the unit
	// launched. receive-pack streamed, quarantined and fsck'd those objects.
	store := AppRepo(root, req.App)
	if _, err := os.Stat(store); err != nil {
		return operationPayload{}, &stageError{stage: "unpack", err: fmt.Errorf("App source repository is unavailable: %w", err)}
	}
	if _, err := GitRun(context.Background(), store, nil, nil, "cat-file", "-e", req.Commit+"^{commit}"); err != nil {
		return operationPayload{}, &stageError{stage: "unpack", err: fmt.Errorf("pushed commit is unavailable: %w", err)}
	}

	builds := filepath.Join(root, "source", "builds")
	buildDir := filepath.Join(builds, operationID)
	if err := os.MkdirAll(buildDir, 0700); err != nil {
		return operationPayload{}, &stageError{stage: "checkout", err: err}
	}
	defer os.RemoveAll(buildDir)
	indexPath := filepath.Join(builds, "."+operationID+".index")
	defer os.Remove(indexPath)
	indexEnv := []string{"GIT_INDEX_FILE=" + indexPath}
	if _, err := GitRun(context.Background(), store, indexEnv, nil, "read-tree", req.Commit); err != nil {
		return operationPayload{}, &stageError{stage: "checkout", err: err}
	}
	if _, err := GitRun(context.Background(), store, indexEnv, nil, "--work-tree="+buildDir, "checkout-index", "--all"); err != nil {
		return operationPayload{}, &stageError{stage: "checkout", err: err}
	}

	appData, err := os.ReadFile(filepath.Join(buildDir, "app.toml"))
	if err != nil {
		return operationPayload{}, &stageError{stage: "manifest", err: err}
	}
	m, err := manifest.ParseAppManifest(appData)
	if err != nil {
		return operationPayload{}, &stageError{stage: "manifest", err: err}
	}
	if m.App != strings.TrimPrefix(req.App, "a_") {
		return operationPayload{}, &stageError{stage: "manifest", err: errors.New("manifest App does not match operation App")}
	}
	boxData, err := os.ReadFile(boxConfigPath())
	if err != nil {
		return operationPayload{}, &stageError{stage: "manifest", err: err}
	}
	box, err := manifest.ParseBoxConfig(boxData)
	if err != nil {
		return operationPayload{}, &stageError{stage: "manifest", err: err}
	}

	buildCtx, cancel := context.WithTimeout(context.Background(), buildDeadline)
	buildOutput, err := PodmanRun(buildCtx, "build", "--file", filepath.Join(buildDir, "Dockerfile"), "--quiet", buildDir)
	deadlineErr := buildCtx.Err()
	cancel()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(deadlineErr, context.DeadlineExceeded) {
			return operationPayload{}, &stageError{stage: "build", err: errors.New("build deadline exceeded")}
		}
		return operationPayload{}, &stageError{stage: "build", err: err}
	}
	imageDigest, err := parseImageDigest(buildOutput)
	if err != nil {
		return operationPayload{}, &stageError{stage: "build", err: err}
	}
	// SPEC §13 requires retained image state to be durably flushed before it is
	// trusted. Flush container storage before publishing the immutable Version.
	if err := flushContainerStorage(context.Background()); err != nil {
		return operationPayload{}, &stageError{stage: "build", err: err}
	}

	routes := make([]records.Route, 0, len(m.Routes))
	for _, route := range m.Routes {
		host := route.Host
		// The manifest default is expressed against the registered box name,
		// while serving is bound to the box domain from box.toml. Explicit route
		// hosts remain the reviewed host values.
		if route.Name == "web" && route.Path == "/" && host == strings.TrimPrefix(req.App, "a_")+"."+m.Box {
			host = strings.TrimPrefix(req.App, "a_") + "." + box.Domain
		}
		routes = append(routes, records.Route{Name: route.Name, Host: host, Path: route.Path, Process: route.Process})
	}
	if err := validateRouteHostGrant(routeHosts(routes), strings.TrimPrefix(req.App, "a_"), box.Domain); err != nil {
		return operationPayload{}, &stageError{stage: "resolve", err: err}
	}
	routed := make(map[string]bool, len(routes))
	for _, route := range routes {
		routed[route.Process] = true
	}
	processes := make([]records.Process, 0, len(m.Processes))
	var imagePorts []int
	imagePortsResolved := false
	for _, resolved := range m.Processes {
		port := 0
		var parseErr error
		if routed[resolved.Name] {
			if resolved.Port != nil {
				port = *resolved.Port
			} else {
				if !imagePortsResolved {
					exposed, inspectErr := PodmanRun(context.Background(), "inspect", "--format={{json .Config.ExposedPorts}}", imageDigest)
					if inspectErr != nil {
						return operationPayload{}, &stageError{stage: "resolve", err: inspectErr}
					}
					imagePorts, parseErr = exposedPorts(exposed)
					if parseErr != nil {
						return operationPayload{}, &stageError{stage: "resolve", err: parseErr}
					}
					imagePortsResolved = true
				}
				port, parseErr = resolveProcessPort(resolved.Name, nil, true, imagePorts)
				if parseErr != nil {
					return operationPayload{}, &stageError{stage: "resolve", err: parseErr}
				}
			}
			if resolved.Port != nil {
				port, err = resolveProcessPort(resolved.Name, resolved.Port, true, nil)
				if err != nil {
					return operationPayload{}, &stageError{stage: "resolve", err: err}
				}
			}
		}

		process := records.Process{Name: resolved.Name, Port: port, HealthcheckHTTP: healthcheck(resolved.Healthcheck)}
		switch resolved.Command.Kind {
		case manifest.CommandImageDefault:
			process.CommandForm = "none"
		case manifest.CommandShell:
			process.CommandForm, process.Shell = "shell", resolved.Command.Shell
		case manifest.CommandExec:
			process.CommandForm, process.Exec = "exec", append([]string(nil), resolved.Command.Args...)
		default:
			return operationPayload{}, &stageError{stage: "resolve", err: errors.New("unsupported process command")}
		}
		limits := resolved.Limits
		if limits == nil {
			limits = box.DefaultLimits
		}
		if limits != nil {
			process.Limits = &records.ProcessLimits{Memory: limits.Memory, CPU: limits.CPU}
		}
		processes = append(processes, process)
	}

	var published operationPayload
	if err := records.WithAppLock(root, req.App, func() error {
		if _, err := records.LoadApp(root, strings.TrimPrefix(req.App, "a_")); err != nil {
			return err
		}
		versionID, err := records.NextVersionID(root, req.App)
		if err != nil {
			return err
		}
		bindings, err := captureVersionBindings(root, req.App, m.Bindings)
		if err != nil {
			return err
		}
		v := records.Version{
			Schema: 1, ID: versionID, App: req.App, CreatedAt: protocol.NewTimestamp(time.Now().UTC()),
			Actor: req.Actor, Sponsor: req.Sponsor, Message: req.Message,
			SourceCommit: req.Commit, SourceRequest: req.SourceRequest,
			ClientVersion: clientVersion, ImageDigest: imageDigest,
			Processes: processes, Routes: routes,
			Vars: cloneVars(m.Vars), Bindings: bindings,
		}
		v.SpecDigest, err = records.VersionSpecDigest(v)
		if err != nil {
			return err
		}
		if err := records.CreateVersion(root, v); err != nil {
			return err
		}
		published = operationPayload{versionID: versionID, imageDigest: imageDigest}
		return nil
	}); err != nil {
		return operationPayload{}, &stageError{stage: "publish", err: err}
	}
	return published, nil
}

func routeHosts(routes []records.Route) []string {
	hosts := make([]string, len(routes))
	for i, route := range routes {
		hosts[i] = route.Host
	}
	return hosts
}

func validateRouteHostGrant(hosts []string, app, domain string) error {
	appHost := app + "." + domain
	offending := make([]string, 0)
	for _, host := range hosts {
		if host != appHost && !strings.HasSuffix(host, "."+domain) {
			offending = append(offending, host)
		}
	}
	if len(offending) != 0 {
		return &RouteHostNotGrantedError{Hosts: offending, Domain: domain}
	}
	return nil
}

func storageRoot() string {
	if root := os.Getenv("SHIP_STORAGE_ROOT"); root != "" {
		return root
	}
	return "/var/lib/ship"
}

func boxConfigPath() string {
	if path := os.Getenv("SHIP_BOX_CONFIG"); path != "" {
		return path
	}
	return defaultBoxConfig
}

// AppRepo is the App's bare source repository. The gateway creates it, with the
// durability and policy configuration SPEC §19 requires, before any push.
func AppRepo(root, appID string) string {
	return filepath.Join(root, "source", "repos", appID+".git")
}

func defaultGitRun(ctx context.Context, gitDir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + gitDir}, args...)...)
	cmd.Stdin = stdin
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func defaultPodmanRun(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "podman", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func defaultSyncRun(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "sync", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func flushContainerStorage(ctx context.Context) error {
	if _, err := SyncRun(ctx, "-f", "/var/lib/containers/storage"); err == nil {
		return nil
	}
	if _, err := SyncRun(ctx); err != nil {
		return fmt.Errorf("container storage durability flush failed: %w", err)
	}
	return nil
}

func parseImageDigest(output []byte) (string, error) {
	digest := strings.TrimSpace(string(output))
	if imageDigestRE.MatchString(digest) {
		return "sha256:" + strings.ToLower(strings.TrimPrefix(digest, "sha256:")), nil
	}
	return "", errors.New("podman build did not return an immutable image digest")
}

func exposedPorts(data []byte) ([]int, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid Podman EXPOSE metadata: %w", err)
	}
	ports := make([]int, 0, len(raw))
	for key := range raw {
		portText := strings.TrimSuffix(key, "/tcp")
		if strings.Contains(portText, "/") {
			return nil, fmt.Errorf("invalid exposed port %q", key)
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid exposed port %q", key)
		}
		ports = append(ports, port)
	}
	return ports, nil
}

func resolveProcessPort(name string, declared *int, routed bool, exposed []int) (int, error) {
	if !routed {
		return 0, nil
	}
	if declared != nil {
		if *declared < 1 || *declared > 65535 {
			return 0, fmt.Errorf("process %q resolved port is outside 1..65535", name)
		}
		return *declared, nil
	}
	if len(exposed) != 1 {
		return 0, fmt.Errorf("process %q has no declared port and image exposes %d ports; declare processes.%s.port or expose exactly one port", name, len(exposed), name)
	}
	return exposed[0], nil
}

func healthcheck(h *manifest.Healthcheck) string {
	if h == nil {
		return ""
	}
	if h.HTTP != "" {
		return h.HTTP
	}
	if h.Command == nil {
		return ""
	}
	encoded, err := json.Marshal(struct {
		Kind  string   `json:"kind"`
		Shell string   `json:"shell,omitempty"`
		Args  []string `json:"args,omitempty"`
	}{Kind: string(h.Command.Kind), Shell: h.Command.Shell, Args: h.Command.Args})
	if err != nil {
		return ""
	}
	return "command:" + string(encoded)
}

func cloneVars(vars map[string]string) map[string]string {
	copy := make(map[string]string, len(vars))
	for key, value := range vars {
		copy[key] = value
	}
	return copy
}

func captureVersionBindings(root, appID string, bindings map[string]string) (map[string]records.VersionBinding, error) {
	result := make(map[string]records.VersionBinding, len(bindings))
	for binding, resourceName := range bindings {
		resource, err := records.LoadResource(root, resourceName)
		if err != nil {
			return nil, fmt.Errorf("capture Resource %q for binding %s: %w", resourceName, binding, err)
		}
		granted := false
		for _, grant := range resource.Grants {
			if grant == appID {
				granted = true
				break
			}
		}
		if !granted {
			return nil, fmt.Errorf("capture Resource %q for binding %s: App %q grant was revoked", resourceName, binding, appID)
		}
		result[binding] = records.VersionBinding{Resource: resourceName, Kind: resource.Kind}
	}
	return result, nil
}

func writeFailure(root, operationID, action string, start time.Time, stage, message string, cause error) error {
	result := records.OperationResult{
		Schema: 1, ID: operationID, Action: action, Success: false,
		StartTime: protocol.NewTimestamp(start), EndTime: protocol.NewTimestamp(time.Now().UTC()), Stage: stage,
		Error: &records.OperationError{Code: stage + "_failed", Message: message},
	}
	if err := records.WriteOperationResult(root, result); err != nil {
		return fmt.Errorf("%v; write terminal result: %w", cause, err)
	}
	return cause
}
