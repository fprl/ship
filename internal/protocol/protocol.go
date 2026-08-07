// Package protocol implements Ship's versioned gateway framing.
package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	Version        = 1
	MaxHeaderBytes = 64 * 1024
)

var (
	commitPattern        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sourceRequestPattern = regexp.MustCompile(`^[a-z2-7]{20,64}$`)
	namePattern          = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
)

const (
	CodeUnsupported       = "unsupported"
	CodeProtocolViolation = "protocol_violation"
	CodeNotImplemented    = "not_implemented"
	CodeUnauthorized      = "unauthorized"
	CodeAlreadyExists     = "already_exists"
	CodeNotFound          = "not_found"
	CodeInvalidName       = "invalid_name"
)

// Request is the strict JSON header. Args is decoded into an action-specific
// type by DecodeArgs; it is never interpreted as an untyped JSON object.
type Request struct {
	Protocol      int             `json:"protocol"`
	RequestID     string          `json:"request_id"`
	Action        string          `json:"action"`
	App           string          `json:"app"`
	Args          json.RawMessage `json:"args"`
	BodyKind      string          `json:"body_kind"`
	BodyBytes     int64           `json:"body_bytes"`
	BodySHA256    string          `json:"body_sha256"`
	ClientVersion string          `json:"client_version"`
	parsedArgs    ActionArgs
}

type AppCreateArgs struct {
	Name string `json:"name"`
}
type AppInspectArgs struct {
	Name string `json:"name"`
}
type VersionCreateArgs struct {
	// Commit is the pushed source commit; SourceRequest keys the immutable
	// upload ref the box must find it under. The box refuses the pair unless
	// that ref points at exactly that commit.
	Commit        string `json:"commit"`
	SourceRequest string `json:"source_request"`
	Message       string `json:"message,omitempty"`
}

type DeployArgs struct {
	Version string `json:"version"`
}
type RollbackArgs struct{}
type OperationInspectArgs struct {
	Operation string `json:"operation"`
}
type VersionListArgs struct{}
type VersionInspectArgs struct {
	Version string `json:"version"`
}
type DeploymentListArgs struct{}
type ResourceCreateArgs struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}
type ResourceListArgs struct{}
type ResourceInspectArgs struct {
	Name string `json:"name"`
}
type ResourceGrantArgs struct {
	Name string `json:"name"`
	App  string `json:"app"`
}
type ResourceRevokeArgs struct {
	Name string `json:"name"`
	App  string `json:"app"`
}
type ResourceRemoveArgs struct {
	Name string `json:"name"`
}

type ActionArgs interface{ actionArgs() }

func (*AppCreateArgs) actionArgs()        {}
func (*AppInspectArgs) actionArgs()       {}
func (*VersionCreateArgs) actionArgs()    {}
func (*DeployArgs) actionArgs()           {}
func (*RollbackArgs) actionArgs()         {}
func (*OperationInspectArgs) actionArgs() {}
func (*VersionListArgs) actionArgs()      {}
func (*VersionInspectArgs) actionArgs()   {}
func (*DeploymentListArgs) actionArgs()   {}
func (*ResourceCreateArgs) actionArgs()   {}
func (*ResourceListArgs) actionArgs()     {}
func (*ResourceInspectArgs) actionArgs()  {}
func (*ResourceGrantArgs) actionArgs()    {}
func (*ResourceRevokeArgs) actionArgs()   {}
func (*ResourceRemoveArgs) actionArgs()   {}

func (r Request) TypedArgs() ActionArgs { return r.parsedArgs }

type AppRecordResult struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt Timestamp `json:"created_at"`
	Creator   string    `json:"creator"`
	Sponsor   string    `json:"sponsor"`
}

type AppInspectCurrent struct {
	Deployment string `json:"deployment"`
	Version    string `json:"version"`
}

type AppInspectProcess struct {
	Name      string `json:"name"`
	Container string `json:"container"`
	Running   bool   `json:"running"`
	Port      int    `json:"port"`
}

type AppInspectRoute struct {
	Host string `json:"host"`
}

type AppInspectResult struct {
	AppRecordResult
	Current   AppInspectCurrent   `json:"current"`
	Processes []AppInspectProcess `json:"processes"`
	Route     AppInspectRoute     `json:"route"`
}

type VersionSummary struct {
	ID            string    `json:"id"`
	CreatedAt     Timestamp `json:"created_at"`
	Actor         string    `json:"actor"`
	Message       string    `json:"message"`
	ImageDigest   string    `json:"image_digest"`
	SourceCommit  string    `json:"source_commit"`
	SourceRequest string    `json:"source_request"`
}
type ProcessLimits struct {
	Memory string  `json:"memory,omitempty"`
	CPU    float64 `json:"cpu,omitempty"`
}
type VersionProcess struct {
	Name            string         `json:"name"`
	CommandForm     string         `json:"command_form"`
	Shell           string         `json:"shell,omitempty"`
	Exec            []string       `json:"exec,omitempty"`
	Port            int            `json:"port"`
	Limits          *ProcessLimits `json:"limits,omitempty"`
	HealthcheckHTTP string         `json:"healthcheck_http,omitempty"`
}
type VersionRoute struct {
	Name    string `json:"name"`
	Host    string `json:"host"`
	Path    string `json:"path"`
	Process string `json:"process"`
}
type VersionProjection struct {
	Schema        int               `json:"schema"`
	ID            string            `json:"id"`
	App           string            `json:"app"`
	CreatedAt     Timestamp         `json:"created_at"`
	Actor         string            `json:"actor"`
	Sponsor       string            `json:"sponsor"`
	Message       string            `json:"message"`
	SourceCommit  string            `json:"source_commit"`
	SourceRequest string            `json:"source_request"`
	ClientVersion string            `json:"client_version"`
	ImageDigest   string            `json:"image_digest"`
	Processes     []VersionProcess  `json:"processes"`
	Routes        []VersionRoute    `json:"routes"`
	Vars          map[string]string `json:"vars"`
	Bindings      map[string]string `json:"bindings"`
	SpecDigest    string            `json:"spec_digest"`
}
type VersionListResult struct {
	Versions []VersionSummary `json:"versions"`
}
type VersionInspectResult struct {
	Version VersionProjection `json:"version"`
}
type DeploymentSummary struct {
	ID               string    `json:"id"`
	Version          string    `json:"version"`
	Parent           string    `json:"parent"`
	Actor            string    `json:"actor"`
	CreatedAt        Timestamp `json:"created_at"`
	Reason           string    `json:"reason"`
	TriggerOperation string    `json:"trigger_operation"`
}
type DeploymentListResult struct {
	Deployments []DeploymentSummary `json:"deployments"`
}

type ResourceResult struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Kind   string            `json:"kind"`
	Policy map[string]string `json:"policy"`
	Grants []string          `json:"grants"`
}
type ResourceListResult struct {
	Resources []ResourceResult `json:"resources"`
}
type ResourceRemoveResult struct {
	Name string `json:"name"`
}

type VersionCreateResult struct {
	Operation string `json:"operation"`
}
type DeployResult struct {
	Operation string `json:"operation"`
}
type RollbackResult struct {
	Operation string `json:"operation"`
}
type OperationInspectResult struct {
	Operation    string `json:"operation"`
	Action       string `json:"action"`
	Active       bool   `json:"active"`
	Stage        string `json:"stage,omitempty"`
	Success      *bool  `json:"success,omitempty"`
	Error        *Error `json:"error,omitempty"`
	VersionID    string `json:"version_id,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`
	ImageDigest  string `json:"image_digest,omitempty"`
}

// Error is the product-wide safe error envelope. Details are deliberately
// limited to safe, typed fields in this increment.
type Error struct {
	Code    string        `json:"code"`
	Message string        `json:"message"`
	Details *ErrorDetails `json:"details,omitempty"`
}

type ErrorDetails struct {
	Action string `json:"action,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

type Response struct {
	Protocol  int             `json:"protocol"`
	RequestID string          `json:"request_id"`
	OK        bool            `json:"ok"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}

func NewNotImplemented(requestID, action string) Response {
	return Response{Protocol: Version, RequestID: requestID, Error: &Error{
		Code: CodeNotImplemented, Message: "this command is not implemented yet",
		Details: &ErrorDetails{Action: action},
	}}
}

func NewAppResult(requestID string, app AppRecordResult) Response {
	return NewResult(requestID, app)
}

func NewResult(requestID string, result any) Response {
	data, err := json.Marshal(result)
	if err != nil {
		return Response{Protocol: Version, RequestID: requestID, Error: &Error{Code: CodeProtocolViolation, Message: "could not encode result"}}
	}
	return Response{Protocol: Version, RequestID: requestID, OK: true, Result: data}
}

func DecodeResult(action string, result json.RawMessage) (any, error) {
	if len(result) == 0 {
		return nil, errors.New("missing result")
	}
	decode := func(dst any) error { return decodeStrict(result, dst) }
	switch action {
	case "app.create":
		var value AppRecordResult
		if err := decode(&value); err != nil || value.ID == "" || value.Name == "" || value.Creator == "" || value.Sponsor == "" || value.CreatedAt.IsZero() {
			return nil, errors.New("invalid App result")
		}
		return value, nil
	case "app.inspect":
		var value AppInspectResult
		if err := decode(&value); err != nil || value.ID == "" || value.Name == "" || value.Creator == "" || value.Sponsor == "" || value.CreatedAt.IsZero() {
			return nil, errors.New("invalid app.inspect result")
		}
		return value, nil
	case "version.create":
		var value VersionCreateResult
		if err := decode(&value); err != nil || value.Operation == "" {
			return nil, errors.New("invalid version.create result")
		}
		return value, nil
	case "operation.inspect":
		var value OperationInspectResult
		if err := decode(&value); err != nil || value.Operation == "" || value.Action == "" {
			return nil, errors.New("invalid operation.inspect result")
		}
		return value, nil
	case "deploy":
		var value DeployResult
		if err := decode(&value); err != nil || value.Operation == "" {
			return nil, errors.New("invalid deploy result")
		}
		return value, nil
	case "rollback":
		var value RollbackResult
		if err := decode(&value); err != nil || value.Operation == "" {
			return nil, errors.New("invalid rollback result")
		}
		return value, nil
	case "version.list":
		var value VersionListResult
		if err := decode(&value); err != nil {
			return nil, errors.New("invalid version.list result")
		}
		return value, nil
	case "version.inspect":
		var value VersionInspectResult
		if err := decode(&value); err != nil || value.Version.ID == "" || value.Version.App == "" || value.Version.CreatedAt.IsZero() {
			return nil, errors.New("invalid version.inspect result")
		}
		return value, nil
	case "deployment.list":
		var value DeploymentListResult
		if err := decode(&value); err != nil {
			return nil, errors.New("invalid deployment.list result")
		}
		return value, nil
	case "resource.create", "resource.inspect", "resource.grant", "resource.revoke":
		var value ResourceResult
		if err := decode(&value); err != nil || value.ID == "" || value.Name == "" || value.Kind == "" {
			return nil, fmt.Errorf("invalid %s result", action)
		}
		return value, nil
	case "resource.list":
		var value ResourceListResult
		if err := decode(&value); err != nil {
			return nil, errors.New("invalid resource.list result")
		}
		return value, nil
	case "resource.remove":
		var value ResourceRemoveResult
		if err := decode(&value); err != nil || value.Name == "" {
			return nil, errors.New("invalid resource.remove result")
		}
		return value, nil
	default:
		return nil, errors.New("unsupported action result")
	}
}

// DecodeRequest validates the header, decodes action arguments strictly, and
// returns the exact body bytes declared by the header.
func DecodeRequest(data []byte) (Request, []byte, error) {
	lineEnd := bytes.IndexByte(data, '\n')
	if lineEnd < 0 || lineEnd+1 > MaxHeaderBytes {
		return Request{}, nil, protocolError("header must be one bounded JSON line")
	}
	line := data[:lineEnd]
	if len(line) > MaxHeaderBytes || !utf8.Valid(line) {
		return Request{}, nil, protocolError("invalid or oversized header")
	}
	var req Request
	if err := decodeStrict(line, &req); err != nil {
		return Request{}, nil, protocolError("invalid request header: %v", err)
	}
	if err := req.validate(); err != nil {
		return Request{}, nil, err
	}
	if err := req.DecodeArgs(); err != nil {
		return Request{}, nil, err
	}
	if int64(len(data)-lineEnd-1) != req.BodyBytes {
		return Request{}, nil, protocolError("body length does not match body_bytes")
	}
	body := data[lineEnd+1:]
	hash := sha256.Sum256(body)
	if hex.EncodeToString(hash[:]) != req.BodySHA256 {
		return Request{}, nil, protocolError("body sha256 does not match body_sha256")
	}
	return req, body, nil
}

func (r Request) validate() error {
	if r.Protocol != Version || r.RequestID == "" || r.Action == "" || r.BodyBytes < 0 || r.BodySHA256 == "" || r.ClientVersion == "" {
		return protocolError("invalid request envelope")
	}
	if len(r.BodySHA256) != sha256.Size*2 || strings.ToLower(r.BodySHA256) != r.BodySHA256 {
		return protocolError("invalid body_sha256")
	}
	if _, err := hex.DecodeString(r.BodySHA256); err != nil {
		return protocolError("invalid body_sha256")
	}
	// No v0 action carries a body: source travels as a git push (SPEC §7), so
	// the gateway reads a bounded header and nothing else. A future
	// body-bearing action streams per SPEC §8 rather than relaxing this.
	if r.BodyKind != "none" || r.BodyBytes != 0 {
		return protocolError("%s cannot have a body", r.Action)
	}
	return nil
}

func (r *Request) DecodeArgs() error {
	var target ActionArgs
	switch r.Action {
	case "app.create":
		target = &AppCreateArgs{}
	case "app.inspect":
		target = &AppInspectArgs{}
	case "version.create":
		target = &VersionCreateArgs{}
	case "deploy":
		target = &DeployArgs{}
	case "rollback":
		target = &RollbackArgs{}
	case "operation.inspect":
		target = &OperationInspectArgs{}
	case "version.list":
		target = &VersionListArgs{}
	case "version.inspect":
		target = &VersionInspectArgs{}
	case "deployment.list":
		target = &DeploymentListArgs{}
	case "resource.create":
		target = &ResourceCreateArgs{}
	case "resource.list":
		target = &ResourceListArgs{}
	case "resource.inspect":
		target = &ResourceInspectArgs{}
	case "resource.grant":
		target = &ResourceGrantArgs{}
	case "resource.revoke":
		target = &ResourceRevokeArgs{}
	case "resource.remove":
		target = &ResourceRemoveArgs{}
	default:
		return &Error{Code: CodeUnsupported, Message: "action is not supported"}
	}
	if len(r.Args) == 0 {
		return protocolError("args is required")
	}
	if err := decodeStrict(r.Args, target); err != nil {
		return protocolError("invalid action arguments: %v", err)
	}
	if args, ok := target.(*DeployArgs); ok && args.Version == "" {
		return protocolError("deploy version is required")
	}
	if args, ok := target.(*VersionInspectArgs); ok && args.Version == "" {
		return protocolError("version is required")
	}
	if args, ok := target.(*VersionCreateArgs); ok {
		if !commitPattern.MatchString(args.Commit) {
			return protocolError("version.create requires a lowercase 40-hex commit")
		}
		if !sourceRequestPattern.MatchString(args.SourceRequest) {
			return protocolError("version.create requires a well-formed source_request")
		}
	}
	validateResourceName := func(name string) error {
		if !namePattern.MatchString(name) {
			return protocolError("resource name must be a lowercase slug")
		}
		return nil
	}
	validPublicAppName := func(name string) error {
		if strings.HasPrefix(name, "a_") {
			return protocolError("resource grant/revoke requires public App name %q, not App ID %q", strings.TrimPrefix(name, "a_"), name)
		}
		if !namePattern.MatchString(name) {
			return protocolError("resource grant/revoke requires a public App name")
		}
		return nil
	}
	switch args := target.(type) {
	case *ResourceCreateArgs:
		if args.Kind != "volume" && args.Kind != "sqlite" {
			return protocolError("resource kind must be volume or sqlite")
		}
		if err := validateResourceName(args.Name); err != nil {
			return err
		}
	case *ResourceInspectArgs:
		if err := validateResourceName(args.Name); err != nil {
			return err
		}
	case *ResourceGrantArgs:
		if err := validateResourceName(args.Name); err != nil {
			return err
		}
		if err := validPublicAppName(args.App); err != nil {
			return err
		}
	case *ResourceRevokeArgs:
		if err := validateResourceName(args.Name); err != nil {
			return err
		}
		if err := validPublicAppName(args.App); err != nil {
			return err
		}
	case *ResourceRemoveArgs:
		if err := validateResourceName(args.Name); err != nil {
			return err
		}
	}
	r.parsedArgs = target
	return nil
}

func EncodeResponse(w io.Writer, response Response) error {
	data, err := json.Marshal(response)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

// DecodeResponse strictly decodes one response line, rejecting unknown and
// duplicate fields as well as trailing JSON.
func DecodeResponse(data []byte) (Response, error) {
	var response Response
	if err := decodeStrict(data, &response); err != nil {
		return Response{}, err
	}
	if response.Protocol != Version || response.RequestID == "" ||
		(response.OK && len(response.Result) == 0) || (response.OK && response.Error != nil) ||
		(!response.OK && response.Error == nil) || (!response.OK && len(response.Result) != 0) {
		return Response{}, errors.New("invalid response envelope")
	}
	return response, nil
}

func decodeStrict(data []byte, dst any) error {
	if err := rejectDuplicateKeys(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON input")
	}
	return nil
}

func rejectDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var walk func(json.Token) error
	walk = func(tok json.Token) error {
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		if d == '{' {
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("invalid object key")
				}
				if seen[name] {
					return fmt.Errorf("duplicate JSON object key %q", name)
				}
				seen[name] = true
				value, err := dec.Token()
				if err != nil {
					return err
				}
				if err := walk(value); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		}
		if d == '[' {
			for dec.More() {
				value, err := dec.Token()
				if err != nil {
					return err
				}
				if err := walk(value); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		}
		return errors.New("unexpected JSON delimiter")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := walk(tok); err != nil {
		return err
	}
	_, err = dec.Token()
	if err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON input")
		}
		return err
	}
	return nil
}

func protocolError(message string, args ...any) error {
	return &Error{Code: CodeProtocolViolation, Message: fmt.Sprintf(message, args...)}
}
