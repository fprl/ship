// Package runtime projects immutable Versions into short-lived Podman
// executions and observes the facts needed by readiness and routing.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ship/internal/records"
)

const (
	defaultReadinessTimeout  = 60 * time.Second
	defaultReadinessEvery    = time.Second
	defaultStabilityWindow   = 10 * time.Second
	commandHealthcheckPrefix = "command:"
)

var (
	readinessTimeout = defaultReadinessTimeout
	readinessEvery   = defaultReadinessEvery
	stabilityWindow  = defaultStabilityWindow
)

// PodmanRun is the single injectable boundary for Podman. The arguments are
// the arguments after the podman executable.
var PodmanRun = defaultPodmanRun

var errNotRunning = errors.New("container is not running")

// ErrInvalidImageDigest identifies an image reference that is not an
// immutable sha256 digest.
var ErrInvalidImageDigest = errors.New("invalid image digest")

// ErrResourceGrantRevoked is returned when a retained Version no longer has
// permission to project one of its Resource bindings.
var ErrResourceGrantRevoked = errors.New("resource grant revoked")

// ErrResourceUnavailable is returned when a retained Version refers to a
// Resource that cannot be loaded at start time.
var ErrResourceUnavailable = errors.New("resource unavailable")

// ErrResourceKindChanged is returned when a retained Version's Resource
// projection no longer matches the Resource kind captured at creation.
var ErrResourceKindChanged = errors.New("resource kind changed")

var imageDigestPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// NormalizeImageDigest accepts Podman's bare image ID and the OCI-style
// sha256-prefixed form, returning the one form used at every Podman image
// boundary.
func NormalizeImageDigest(reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	if strings.HasPrefix(reference, "sha256:") {
		reference = strings.TrimPrefix(reference, "sha256:")
	}
	if !imageDigestPattern.MatchString(reference) {
		return "", fmt.Errorf("%w: %q", ErrInvalidImageDigest, reference)
	}
	return "sha256:" + strings.ToLower(reference), nil
}

// UnhealthyError is returned when a candidate cannot pass its readiness gate.
type UnhealthyError struct {
	Container string
	Reason    string
}

func (e *UnhealthyError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("container %s is unhealthy", e.Container)
	}
	return fmt.Sprintf("container %s is unhealthy: %s", e.Container, e.Reason)
}

// ManagedContainer is an observation from Podman's label-filtered listing.
type ManagedContainer struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Labels  map[string]string `json:"labels"`
	Running bool              `json:"running"`
	// Terminal is true only when Podman's observed state is definitively one
	// of the states in which the container cannot mount or resume a Resource.
	// An absent, unknown, or non-terminal state is deliberately false.
	Terminal bool `json:"terminal"`
}

// ContainerName deterministically identifies an execution. It is an opaque
// convenience identity, not an authority that callers need to parse.
func ContainerName(v records.Version, processName string) string {
	return "ship-" + v.App + "-" + v.ID + "-" + processName
}

// BindingGrantError identifies the exact binding that prevented a Version
// from starting. Resource names and grant state are durable inputs, not
// container labels.
type BindingGrantError struct {
	App      string
	Version  string
	Binding  string
	Resource string
	Cause    error
}

func (e *BindingGrantError) Error() string {
	if errors.Is(e.Cause, ErrResourceGrantRevoked) {
		return fmt.Sprintf("start refused: Resource %q grant for App %q was revoked (binding %q, Version %q)", e.Resource, e.App, e.Binding, e.Version)
	}
	if errors.Is(e.Cause, ErrResourceKindChanged) {
		return fmt.Sprintf("start refused: Resource %q kind changed for binding %q in Version %q: %v", e.Resource, e.Binding, e.Version, e.Cause)
	}
	return fmt.Sprintf("start refused: Resource %q is unavailable for binding %q in Version %q: %v", e.Resource, e.Binding, e.Version, e.Cause)
}

func (e *BindingGrantError) Unwrap() error { return e.Cause }

type bindingProjection struct {
	Name        string
	Mount       string
	Environment string
}

// ValidateBindings revalidates every current Resource grant for a retained
// Version. It performs no runtime mutation and is safe to call before a
// reuse, recreate, or fresh start decision.
func ValidateBindings(root string, v records.Version) error {
	_, err := bindingProjections(root, v)
	return err
}

func bindingProjections(root string, v records.Version) ([]bindingProjection, error) {
	bindings := make([]string, 0, len(v.Bindings))
	for binding := range v.Bindings {
		bindings = append(bindings, binding)
	}
	sort.Strings(bindings)
	projections := make([]bindingProjection, 0, len(bindings))
	for _, binding := range bindings {
		captured := v.Bindings[binding]
		resourceName := captured.Resource
		resource, err := records.LoadResource(root, resourceName)
		if err != nil {
			return nil, &BindingGrantError{App: v.App, Version: v.ID, Binding: binding, Resource: resourceName, Cause: fmt.Errorf("%w: %v", ErrResourceUnavailable, err)}
		}
		granted := false
		for _, appID := range resource.Grants {
			if appID == v.App {
				granted = true
				break
			}
		}
		if !granted {
			return nil, &BindingGrantError{App: v.App, Version: v.ID, Binding: binding, Resource: resourceName, Cause: ErrResourceGrantRevoked}
		}
		if resource.Kind != captured.Kind {
			return nil, &BindingGrantError{
				App: v.App, Version: v.ID, Binding: binding, Resource: resourceName,
				Cause: fmt.Errorf("%w: captured %q, current %q", ErrResourceKindChanged, captured.Kind, resource.Kind),
			}
		}
		mount := "type=bind,src=" + filepath.Join(root, "resources", resource.ID, "data") + ",dst=/resources/" + binding + ",idmap"
		environment := "/resources/" + binding
		if resource.Kind == "sqlite" {
			environment += "/database.sqlite"
		}
		projections = append(projections, bindingProjection{Name: binding, Mount: mount, Environment: environment})
	}
	return projections, nil
}

// CreateProcessContainer creates and starts a fresh managed execution. The
// storage root is the box's durable state root, so Resource data is mounted
// directly and is never copied into a Version or container label.
func CreateProcessContainer(root string, v records.Version, processName string) (string, error) {
	if processName == "" {
		return "", errors.New("process name is required")
	}
	var process *records.Process
	for i := range v.Processes {
		if v.Processes[i].Name == processName {
			process = &v.Processes[i]
			break
		}
	}
	if process == nil {
		return "", fmt.Errorf("process %q is not present in Version", processName)
	}
	digest, err := NormalizeImageDigest(v.ImageDigest)
	if err != nil {
		return "", err
	}
	projections, err := bindingProjections(root, v)
	if err != nil {
		return "", err
	}
	name := ContainerName(v, processName)
	args := []string{"create", "--name", name,
		"--label", "ship.managed=true",
		"--label", "ship.app=" + v.App,
		"--label", "ship.version=" + v.ID,
		"--label", "ship.process=" + processName,
		"--label", "ship.spec=" + v.SpecDigest,
	}
	environment := make(map[string]string, len(v.Vars)+len(projections))
	for key, value := range v.Vars {
		environment[key] = value
	}
	for _, projection := range projections {
		environment[projection.Name] = projection.Environment
	}
	keys := make([]string, 0, len(environment))
	for key := range environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--env", key+"="+environment[key])
	}
	args = append(args, "--userns=auto")
	for _, projection := range projections {
		args = append(args, "--mount", projection.Mount)
	}
	if process.Limits != nil {
		if process.Limits.Memory != "" {
			args = append(args, "--memory", process.Limits.Memory)
		}
		if process.Limits.CPU > 0 {
			args = append(args, "--cpus", strconv.FormatFloat(process.Limits.CPU, 'f', -1, 64))
		}
	}
	if process.Port > 0 {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1::%d", process.Port))
	}
	args = append(args, "--restart", "always", digest)
	switch process.CommandForm {
	case "none":
	case "shell":
		args = append(args, "/bin/sh", "-c", process.Shell)
	case "exec":
		if len(process.Exec) == 0 {
			return "", errors.New("exec command is empty")
		}
		args = append(args, process.Exec...)
	default:
		return "", fmt.Errorf("unsupported command form %q", process.CommandForm)
	}
	out, err := PodmanRun(context.Background(), args...)
	if err != nil {
		return "", fmt.Errorf("podman create: %w", err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", errors.New("podman create returned no container ID")
	}
	if _, err := PodmanRun(context.Background(), "start", id); err != nil {
		return "", fmt.Errorf("podman start: %w", err)
	}
	return id, nil
}

// ImageExists reports whether Podman can resolve an image digest.
func ImageExists(digest string) bool {
	digest, err := NormalizeImageDigest(digest)
	if err != nil {
		return false
	}
	_, err = PodmanRun(context.Background(), "image", "exists", digest)
	return err == nil
}

// ObservedPort reads the ephemeral loopback host port immediately from Podman.
func ObservedPort(containerNameOrID string, guestPort int) (int, error) {
	out, err := PodmanRun(context.Background(), "port", containerNameOrID, fmt.Sprintf("%d/tcp", guestPort))
	if err != nil {
		return 0, fmt.Errorf("podman port: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i := strings.LastIndex(line, ":"); i >= 0 {
			if !strings.Contains(line[:i], "127.0.0.1") {
				continue
			}
			port, parseErr := strconv.Atoi(strings.TrimSpace(strings.Split(strings.TrimSpace(line[i+1:]), "/")[0]))
			if parseErr == nil && port > 0 && port <= 65535 {
				return port, nil
			}
		}
	}
	return 0, errors.New("podman port returned no loopback host port")
}

type commandHealthcheck struct {
	Kind  string   `json:"kind"`
	Shell string   `json:"shell,omitempty"`
	Args  []string `json:"args,omitempty"`
}

// ReadinessGate waits for HTTP success, command exit zero, or for a
// no-healthcheck container to remain running through the bounded stability
// window. The command form is stored in Process.HealthcheckHTTP using the
// internal command: envelope because the durable records shape is frozen for
// this increment.
func ReadinessGate(v records.Version, processName, containerID string, observedPort int) error {
	var process *records.Process
	for i := range v.Processes {
		if v.Processes[i].Name == processName {
			process = &v.Processes[i]
			break
		}
	}
	if process == nil {
		return fmt.Errorf("process %q is not present in Version", processName)
	}
	if strings.HasPrefix(process.HealthcheckHTTP, commandHealthcheckPrefix) {
		return commandReadiness(process.HealthcheckHTTP, containerID)
	}
	if process.HealthcheckHTTP == "" {
		return stableRunning(containerID)
	}
	path := process.HealthcheckHTTP
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	deadline := time.Now().Add(readinessTimeout)
	client := &http.Client{Timeout: readinessEvery}
	for {
		resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(observedPort) + path)
		if err == nil {
			_, _ = resp.Body.Read(make([]byte, 1))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode <= 399 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return &UnhealthyError{Container: containerID, Reason: "readiness deadline exceeded"}
		}
		time.Sleep(readinessEvery)
	}
}

func commandReadiness(encoded, container string) error {
	var command commandHealthcheck
	if err := json.Unmarshal([]byte(strings.TrimPrefix(encoded, commandHealthcheckPrefix)), &command); err != nil {
		return &UnhealthyError{Container: container, Reason: "invalid command healthcheck: " + err.Error()}
	}
	var argv []string
	switch command.Kind {
	case "shell":
		if command.Shell == "" {
			return &UnhealthyError{Container: container, Reason: "empty shell command healthcheck"}
		}
		argv = []string{"/bin/sh", "-c", command.Shell}
	case "exec":
		if len(command.Args) == 0 {
			return &UnhealthyError{Container: container, Reason: "empty argv command healthcheck"}
		}
		argv = append([]string(nil), command.Args...)
	default:
		return &UnhealthyError{Container: container, Reason: "unsupported command healthcheck form"}
	}

	deadline := time.Now().Add(readinessTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return &UnhealthyError{Container: container, Reason: "readiness deadline exceeded"}
		}
		attempt := remaining
		if attempt > readinessEvery {
			attempt = readinessEvery
		}
		ctx, cancel := context.WithTimeout(context.Background(), attempt)
		_, err := PodmanRun(ctx, append([]string{"exec", container}, argv...)...)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return &UnhealthyError{Container: container, Reason: "readiness deadline exceeded"}
		}
		wait := readinessEvery
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait > 0 {
			time.Sleep(wait)
		}
	}
}

func stableRunning(container string) error {
	start := time.Now()
	for time.Since(start) < stabilityWindow {
		if !running(container) {
			return &UnhealthyError{Container: container, Reason: errNotRunning.Error()}
		}
		time.Sleep(readinessEvery)
	}
	if !running(container) {
		return &UnhealthyError{Container: container, Reason: errNotRunning.Error()}
	}
	return nil
}

// RemoveExecution removes one execution with Podman's bounded forced stop.
func RemoveExecution(containerNameOrID string) error {
	if _, err := PodmanRun(context.Background(), "rm", "--force", "--time=10", containerNameOrID); err != nil {
		return fmt.Errorf("podman rm: %w", err)
	}
	return nil
}

// StopExecution stops one long-running execution without removing it. A
// stopped execution remains an observed object until retention or reconcile
// proves that it is no longer needed.
func StopExecution(containerNameOrID string) error {
	if _, err := PodmanRun(context.Background(), "stop", "--time=10", containerNameOrID); err != nil {
		return fmt.Errorf("podman stop: %w", err)
	}
	return nil
}

// InspectHealthy reports whether Podman can inspect an execution. A failed
// inspect means the execution cannot be trusted, even when ps still lists it.
func InspectHealthy(containerNameOrID string) bool {
	_, err := PodmanRun(context.Background(), "inspect", containerNameOrID)
	return err == nil
}

// FindManaged discovers containers by exact management and App labels.
func FindManaged(appID string) ([]ManagedContainer, error) {
	out, err := PodmanRun(context.Background(), "ps", "--all", "--filter", "label=ship.managed=true", "--filter", "label=ship.app="+appID, "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("podman ps: %w", err)
	}
	return parseContainers(out)
}

func running(container string) bool {
	out, err := PodmanRun(context.Background(), "inspect", "--format={{.State.Running}}", container)
	return err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "true")
}

func parseContainers(data []byte) ([]ManagedContainer, error) {
	var raw []struct {
		ID     string            `json:"Id"`
		ID2    string            `json:"ID"`
		Names  json.RawMessage   `json:"Names"`
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
		State  string            `json:"State"`
		Status string            `json:"Status"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse podman containers: %w", err)
	}
	result := make([]ManagedContainer, 0, len(raw))
	for _, item := range raw {
		id := item.ID
		if id == "" {
			id = item.ID2
		}
		name := item.Name
		if name == "" && len(item.Names) > 0 {
			var names []string
			if json.Unmarshal(item.Names, &names) == nil && len(names) > 0 {
				name = names[0]
			} else {
				_ = json.Unmarshal(item.Names, &name)
			}
		}
		state := strings.TrimSpace(item.State)
		if state == "" {
			state = item.Status
		}
		state = strings.ToLower(state)
		result = append(result, ManagedContainer{
			ID:       id,
			Name:     name,
			Labels:   item.Labels,
			Running:  hasContainerState(state, "running"),
			Terminal: terminalContainerState(state),
		})
	}
	return result, nil
}

func hasContainerState(state, wanted string) bool {
	for _, token := range strings.Fields(state) {
		token = strings.Trim(token, "()[]{}:;,.")
		if token == wanted {
			return true
		}
	}
	return false
}

func terminalContainerState(state string) bool {
	return hasContainerState(state, "exited") || hasContainerState(state, "stopped") || hasContainerState(state, "dead")
}

func defaultPodmanRun(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "podman", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
