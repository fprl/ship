package records

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"ship/internal/protocol"
)

var ErrNotFound = errors.New("record not found")

var (
	versionIDPattern   = regexp.MustCompile(`^v_[1-9][0-9]*$`)
	operationIDPattern = regexp.MustCompile(`^op_[a-z2-7]+$`)
	digestPattern      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:[0-9a-fA-F]{32,}$`)
	commitPattern      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// SourceRequestPattern validates the request ID used for an App's immutable
	// upload ref. Idempotency matches App, action, source request and commit;
	// operation IDs are allocated independently by the box.
	SourceRequestPattern = regexp.MustCompile(`^[a-z2-7]{20,64}$`)
)

type ProcessLimits struct {
	Memory string  `json:"memory,omitempty"`
	CPU    float64 `json:"cpu,omitempty"`
}

type Process struct {
	Name            string         `json:"name"`
	CommandForm     string         `json:"command_form"`
	Shell           string         `json:"shell,omitempty"`
	Exec            []string       `json:"exec,omitempty"`
	Port            int            `json:"port,omitempty"`
	Limits          *ProcessLimits `json:"limits,omitempty"`
	HealthcheckHTTP string         `json:"healthcheck_http,omitempty"`
}

// VersionBinding captures the Resource projection observed when a Version is
// created. The kind is immutable Version input because it determines the
// binding environment shape.
type VersionBinding struct {
	Resource string `json:"resource"`
	Kind     string `json:"kind"`
}

type ExecutionSpec struct {
	ImageDigest string                    `json:"image_digest"`
	Processes   []Process                 `json:"processes"`
	Routes      []Route                   `json:"routes"`
	Vars        map[string]string         `json:"vars"`
	Bindings    map[string]VersionBinding `json:"bindings"`
}

type Route struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Path    string `json:"path"`
	Process string `json:"process"`
}

type Version struct {
	Schema        int                       `json:"schema"`
	ID            string                    `json:"id"`
	App           string                    `json:"app"`
	CreatedAt     protocol.Timestamp        `json:"created_at"`
	Actor         string                    `json:"actor"`
	Sponsor       string                    `json:"sponsor"`
	Message       string                    `json:"message,omitempty"`
	SourceCommit  string                    `json:"source_commit"`
	SourceRequest string                    `json:"source_request"`
	ClientVersion string                    `json:"client_version"`
	ImageDigest   string                    `json:"image_digest"`
	Processes     []Process                 `json:"processes"`
	Routes        []Route                   `json:"routes"`
	Vars          map[string]string         `json:"vars"`
	Bindings      map[string]VersionBinding `json:"bindings"`
	SpecDigest    string                    `json:"spec_digest"`
}

// VersionSpecDigest covers exactly the execution specification. The copied
// slices are sorted so equivalent process and route orderings hash identically.
func VersionSpecDigest(v Version) (string, error) {
	processes := append([]Process(nil), v.Processes...)
	sort.SliceStable(processes, func(i, j int) bool { return processes[i].Name < processes[j].Name })
	routes := append([]Route(nil), v.Routes...)
	sort.SliceStable(routes, func(i, j int) bool {
		if routes[i].Name != routes[j].Name {
			return routes[i].Name < routes[j].Name
		}
		if routes[i].Host != routes[j].Host {
			return routes[i].Host < routes[j].Host
		}
		if routes[i].Path != routes[j].Path {
			return routes[i].Path < routes[j].Path
		}
		return routes[i].Process < routes[j].Process
	})
	value := ExecutionSpec{ImageDigest: v.ImageDigest, Processes: processes, Routes: routes, Vars: v.Vars, Bindings: v.Bindings}
	b, err := encodeRecord(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func validateVersion(v Version) error {
	if v.Schema != 1 || !versionIDPattern.MatchString(v.ID) {
		return fmt.Errorf("invalid Version schema or ID")
	}
	if _, err := validateID(v.App, "a_"); err != nil {
		return fmt.Errorf("invalid Version app: %w", err)
	}
	if err := validateTime(v.CreatedAt); err != nil {
		return err
	}
	if _, err := validateID(v.Actor, "m_"); err != nil {
		return fmt.Errorf("invalid actor: %w", err)
	}
	if _, err := validateID(v.Sponsor, "m_"); err != nil {
		return fmt.Errorf("invalid sponsor: %w", err)
	}
	if !commitPattern.MatchString(v.SourceCommit) || !SourceRequestPattern.MatchString(v.SourceRequest) ||
		!digestPattern.MatchString(v.ImageDigest) || v.ClientVersion == "" {
		return errors.New("invalid Version provenance or image digest")
	}
	if len(v.Processes) == 0 {
		return errors.New("Version requires a process")
	}
	processNames := make(map[string]bool, len(v.Processes))
	for i, process := range v.Processes {
		if process.Name == "" || processNames[process.Name] {
			return errors.New("invalid or duplicate process name")
		}
		if i > 0 && v.Processes[i-1].Name >= process.Name {
			return errors.New("processes must be sorted by name")
		}
		processNames[process.Name] = true
		routed := false
		for _, route := range v.Routes {
			if route.Process == process.Name {
				routed = true
				break
			}
		}
		if (routed && (process.Port < 1 || process.Port > 65535)) || (!routed && process.Port != 0 && (process.Port < 1 || process.Port > 65535)) {
			return errors.New("invalid routed process port")
		}
		switch process.CommandForm {
		case "none":
			if process.Shell != "" || len(process.Exec) != 0 {
				return errors.New("none command must have no command")
			}
		case "shell":
			if process.Shell == "" || len(process.Exec) != 0 {
				return errors.New("invalid shell command")
			}
		case "exec":
			if len(process.Exec) == 0 || process.Shell != "" {
				return errors.New("invalid exec command")
			}
		default:
			return errors.New("command_form must be none, shell, or exec")
		}
	}
	if len(v.Routes) == 0 {
		return errors.New("Version requires a route")
	}
	routePairs := make(map[[2]string]string, len(v.Routes))
	for _, r := range v.Routes {
		if r.Name == "" || r.Host == "" || r.Path == "" || !processNames[r.Process] {
			return errors.New("invalid Version route")
		}
		pair := [2]string{r.Host, r.Path}
		if previous, ok := routePairs[pair]; ok {
			return fmt.Errorf("routes %s and %s have indistinguishable host %q and path %q", previous, r.Name, r.Host, r.Path)
		}
		routePairs[pair] = r.Name
	}
	for k := range v.Vars {
		if !envNamePattern.MatchString(k) {
			return fmt.Errorf("invalid Version variable name %q", k)
		}
	}
	for k, binding := range v.Bindings {
		if !envNamePattern.MatchString(k) || !validSlug(binding.Resource) {
			return fmt.Errorf("invalid Version binding %q=%q", k, binding.Resource)
		}
		if binding.Kind != "volume" && binding.Kind != "sqlite" {
			return fmt.Errorf("invalid Version binding kind %q", binding.Kind)
		}
		if _, exists := v.Vars[k]; exists {
			return fmt.Errorf("Version variable and binding collide at %q", k)
		}
	}
	d, err := VersionSpecDigest(v)
	if err != nil {
		return err
	}
	if v.SpecDigest != d {
		return errors.New("spec_digest does not match execution specification")
	}
	return nil
}

// CreateVersion publishes an immutable Version. The caller must hold the App lock.
func CreateVersion(root string, v Version) error {
	if err := validateVersion(v); err != nil {
		return err
	}
	data, err := encodeRecord(v)
	if err != nil {
		return err
	}
	return publishRecordDir(filepath.Join(root, "apps", v.App, "versions"), v.ID, map[string][]byte{
		"version.json": data,
		"image":        []byte(v.ImageDigest + "\n"),
	})
}

func LoadVersion(root, appID, versionID string) (Version, error) {
	var v Version
	if _, err := validateID(appID, "a_"); err != nil || !versionIDPattern.MatchString(versionID) {
		return v, ErrInvalidID
	}
	err := readRecord(filepath.Join(root, "apps", appID, "versions", versionID, "version.json"), &v, func() error { return validateVersion(v) })
	if os.IsNotExist(err) {
		return v, fmt.Errorf("%w: version %s", ErrNotFound, versionID)
	}
	if err == nil {
		projection, readErr := os.ReadFile(filepath.Join(root, "apps", appID, "versions", versionID, "image"))
		if readErr != nil {
			return v, readErr
		}
		if string(projection) != v.ImageDigest+"\n" {
			return v, errors.New("Version image projection does not match image_digest")
		}
	}
	return v, err
}

// NextVersionID returns the next monotonic ID. The caller must hold the App lock.
func NextVersionID(root, appID string) (string, error) {
	if _, err := validateID(appID, "a_"); err != nil {
		return "", err
	}
	return nextNumericID(filepath.Join(root, "apps", appID, "versions"), "v_", versionIDPattern)
}

func nextNumericID(dir, prefix string, pattern *regexp.Regexp) (string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return prefix + "1", nil
	}
	if err != nil {
		return "", err
	}
	max := int64(0)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			name = strings.TrimSuffix(name, ".json")
		}
		if pattern.MatchString(name) {
			n, _ := strconv.ParseInt(strings.TrimPrefix(name, prefix), 10, 64)
			if n > max {
				max = n
			}
		}
	}
	return prefix + strconv.FormatInt(max+1, 10), nil
}

type OperationRequest struct {
	Schema    int                `json:"schema"`
	ID        string             `json:"id"`
	Action    string             `json:"action"`
	App       string             `json:"app"`
	Actor     string             `json:"actor"`
	Sponsor   string             `json:"sponsor"`
	CreatedAt protocol.Timestamp `json:"created_at"`
	// Target names a deploy or rollback subject; Commit and SourceRequest name
	// version.create's pushed source. They are never both meaningful.
	Target        string `json:"target,omitempty"`
	Commit        string `json:"commit,omitempty"`
	SourceRequest string `json:"source_request,omitempty"`
	Message       string `json:"message,omitempty"`
}

type OperationPayload struct {
	VersionID    string `json:"version_id,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`
	ImageDigest  string `json:"image_digest,omitempty"`
}

type OperationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type OperationResult struct {
	Schema    int                `json:"schema"`
	ID        string             `json:"id"`
	Action    string             `json:"action"`
	Success   bool               `json:"success"`
	StartTime protocol.Timestamp `json:"start_time"`
	EndTime   protocol.Timestamp `json:"end_time"`
	Stage     string             `json:"stage"`
	Error     *OperationError    `json:"error,omitempty"`
	Payload   OperationPayload   `json:"payload,omitempty"`
}

func NewOperationID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "op_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

func validateOperationID(id string) error {
	if !operationIDPattern.MatchString(id) {
		return ErrInvalidID
	}
	return nil
}
func operationDir(root, id string) string { return filepath.Join(root, "operations", id) }

func validateOperationRequest(r OperationRequest) error {
	if r.Schema != 1 || validateOperationID(r.ID) != nil || r.Action == "" {
		return errors.New("invalid operation request")
	}
	if _, err := validateID(r.App, "a_"); err != nil {
		return err
	}
	if _, err := validateID(r.Actor, "m_"); err != nil {
		return err
	}
	if _, err := validateID(r.Sponsor, "m_"); err != nil {
		return err
	}
	return validateTime(r.CreatedAt)
}
func validateOperationResult(r OperationResult) error {
	if r.Schema != 1 || validateOperationID(r.ID) != nil || r.Action == "" || r.Stage == "" {
		return errors.New("invalid operation result")
	}
	if r.StartTime.IsZero() || r.EndTime.IsZero() || r.EndTime.Before(r.StartTime.Time) {
		return errors.New("invalid operation times")
	}
	if r.Success && r.Error != nil || !r.Success && r.Error == nil {
		return errors.New("operation success/error mismatch")
	}
	return nil
}

func CreateOperationRequest(root string, r OperationRequest) error {
	if err := validateOperationRequest(r); err != nil {
		return err
	}
	data, err := encodeRecord(r)
	if err != nil {
		return err
	}
	return publishRecordDir(filepath.Join(root, "operations"), r.ID, map[string][]byte{"request.json": data})
}
func WriteOperationResult(root string, r OperationResult) error {
	if err := validateOperationResult(r); err != nil {
		return err
	}
	b, err := encodeRecord(r)
	if err != nil {
		return err
	}
	return WriteImmutableFile(filepath.Join(operationDir(root, r.ID), "result.json"), b)
}
func LoadOperationRequest(root, id string) (OperationRequest, error) {
	var r OperationRequest
	if err := validateOperationID(id); err != nil {
		return r, err
	}
	err := readRecord(filepath.Join(operationDir(root, id), "request.json"), &r, func() error { return validateOperationRequest(r) })
	if os.IsNotExist(err) {
		return r, fmt.Errorf("%w: operation %s", ErrNotFound, id)
	}
	return r, err
}
func LoadOperationResult(root, id string) (OperationResult, error) {
	var r OperationResult
	if err := validateOperationID(id); err != nil {
		return r, err
	}
	err := readRecord(filepath.Join(operationDir(root, id), "result.json"), &r, func() error { return validateOperationResult(r) })
	if os.IsNotExist(err) {
		return r, fmt.Errorf("%w: operation %s", ErrNotFound, id)
	}
	return r, err
}
