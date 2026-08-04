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
	"strconv"
	"strings"

	"ship/internal/protocol"
)

var ErrNotFound = errors.New("record not found")

var (
	versionIDPattern   = regexp.MustCompile(`^v_[1-9][0-9]*$`)
	operationIDPattern = regexp.MustCompile(`^op_[a-z2-7]+$`)
	digestPattern      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:[0-9a-fA-F]{32,}$`)
	objectIDPattern    = regexp.MustCompile(`^[0-9a-fA-F]{40}$|^[0-9a-fA-F]{64}$`)
)

type ProcessLimits struct {
	Memory string  `json:"memory,omitempty"`
	CPU    float64 `json:"cpu,omitempty"`
}

// Process is the resolved, single process definition in a Version.
type Process struct {
	Name            string         `json:"name"`
	CommandForm     string         `json:"command_form"`
	Shell           string         `json:"shell,omitempty"`
	Exec            []string       `json:"exec,omitempty"`
	Port            int            `json:"port"`
	Limits          *ProcessLimits `json:"limits,omitempty"`
	HealthcheckHTTP string         `json:"healthcheck_http,omitempty"`
}

type Route struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Path    string `json:"path"`
	Process string `json:"process"`
}

type Version struct {
	Schema        int                `json:"schema"`
	ID            string             `json:"id"`
	App           string             `json:"app"`
	CreatedAt     protocol.Timestamp `json:"created_at"`
	Actor         string             `json:"actor"`
	Sponsor       string             `json:"sponsor"`
	Message       string             `json:"message,omitempty"`
	SourceTree    string             `json:"source_tree"`
	ClientVersion string             `json:"client_version"`
	ImageDigest   string             `json:"image_digest"`
	Process       Process            `json:"process"`
	Routes        []Route            `json:"routes"`
	Vars          map[string]string  `json:"vars"`
	SpecDigest    string             `json:"spec_digest"`
}

// specDigest covers exactly image_digest, process, routes, and vars. JSON's
// deterministic struct encoding and sorted map-key encoding make this stable.
func VersionSpecDigest(v Version) (string, error) {
	value := struct {
		ImageDigest string            `json:"image_digest"`
		Process     Process           `json:"process"`
		Routes      []Route           `json:"routes"`
		Vars        map[string]string `json:"vars"`
	}{v.ImageDigest, v.Process, v.Routes, v.Vars}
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
	if !objectIDPattern.MatchString(v.SourceTree) || !digestPattern.MatchString(v.ImageDigest) || v.ClientVersion == "" {
		return errors.New("invalid Version provenance or image digest")
	}
	if v.Process.Name == "" || v.Process.Port < 1 || v.Process.Port > 65535 {
		return errors.New("invalid process")
	}
	switch v.Process.CommandForm {
	case "none":
		if v.Process.Shell != "" || len(v.Process.Exec) != 0 {
			return errors.New("none command must have no command")
		}
	case "shell":
		if v.Process.Shell == "" || len(v.Process.Exec) != 0 {
			return errors.New("invalid shell command")
		}
	case "exec":
		if len(v.Process.Exec) == 0 || v.Process.Shell != "" {
			return errors.New("invalid exec command")
		}
	default:
		return errors.New("command_form must be none, shell, or exec")
	}
	if len(v.Routes) == 0 {
		return errors.New("Version requires a route")
	}
	for _, r := range v.Routes {
		if r.Name == "" || r.Host == "" || r.Path == "" || r.Process != v.Process.Name {
			return errors.New("invalid Version route")
		}
	}
	for k := range v.Vars {
		if k == "" {
			return errors.New("invalid Version variable name")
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
	return publishVersionUnit(filepath.Join(root, "apps", v.App, "versions"), v)
}

func publishVersionUnit(parent string, v Version) error {
	if err := ensureDir(parent); err != nil {
		return err
	}
	dest := filepath.Join(parent, v.ID)
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%w: %s", ErrAlreadyExists, dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	b, err := encodeRecord(v)
	if err != nil {
		return err
	}
	if err = writeFileSync(filepath.Join(tmp, "version.json"), b, 0600); err != nil {
		return err
	}
	if err = writeFileSync(filepath.Join(tmp, "image"), []byte(v.ImageDigest+"\n"), 0600); err != nil {
		return err
	}
	if err = syncTree(tmp); err != nil {
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%w: %s", ErrAlreadyExists, dest)
		}
		return err
	}
	return syncDir(parent)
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
	entries, err := os.ReadDir(filepath.Join(root, "apps", appID, "versions"))
	if os.IsNotExist(err) {
		return "v_1", nil
	}
	if err != nil {
		return "", err
	}
	max := int64(0)
	for _, e := range entries {
		if e.IsDir() && versionIDPattern.MatchString(e.Name()) {
			n, _ := strconv.ParseInt(strings.TrimPrefix(e.Name(), "v_"), 10, 64)
			if n > max {
				max = n
			}
		}
	}
	return "v_" + strconv.FormatInt(max+1, 10), nil
}

type OperationRequest struct {
	Schema     int                `json:"schema"`
	ID         string             `json:"id"`
	Action     string             `json:"action"`
	App        string             `json:"app"`
	Actor      string             `json:"actor"`
	Sponsor    string             `json:"sponsor"`
	CreatedAt  protocol.Timestamp `json:"created_at"`
	Tree       string             `json:"tree,omitempty"`
	Message    string             `json:"message,omitempty"`
	BodySHA256 string             `json:"body_sha256,omitempty"`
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
	return publishRecordDir(filepath.Join(root, "operations"), r.ID, "request.json", r)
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
