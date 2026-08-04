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
	"strings"
	"unicode/utf8"
)

const (
	Version        = 1
	MaxHeaderBytes = 64 * 1024
	MaxBodyBytes   = 512 * 1024 * 1024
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
type SourceNegotiateArgs struct {
	Tree    string   `json:"tree"`
	Objects []string `json:"objects"`
}
type VersionCreateArgs struct {
	Tree    string `json:"tree,omitempty"`
	Message string `json:"message,omitempty"`
}
type DeployArgs struct {
	Version string `json:"version"`
}
type OperationInspectArgs struct {
	Operation string `json:"operation"`
}

type ActionArgs interface{ actionArgs() }

func (*AppCreateArgs) actionArgs()        {}
func (*AppInspectArgs) actionArgs()       {}
func (*SourceNegotiateArgs) actionArgs()  {}
func (*VersionCreateArgs) actionArgs()    {}
func (*DeployArgs) actionArgs()           {}
func (*OperationInspectArgs) actionArgs() {}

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

type AppInspectRuntime struct {
	Container string `json:"container"`
	Running   bool   `json:"running"`
	Port      int    `json:"port"`
}

type AppInspectRoute struct {
	Host string `json:"host"`
}

type AppInspectResult struct {
	AppRecordResult
	Current AppInspectCurrent `json:"current"`
	Runtime AppInspectRuntime `json:"runtime"`
	Route   AppInspectRoute   `json:"route"`
}

// Result is the response result for the current slice. The legacy fields are
// retained only so older walking-skeleton response fixtures remain readable.
type Result struct {
	AppRecordResult
	Action       string             `json:"action,omitempty"`
	Status       string             `json:"status,omitempty"`
	Operation    string             `json:"operation,omitempty"`
	Missing      []string           `json:"missing,omitempty"`
	Active       bool               `json:"active,omitempty"`
	Stage        string             `json:"stage,omitempty"`
	Success      *bool              `json:"success,omitempty"`
	Error        *Error             `json:"error,omitempty"`
	VersionID    string             `json:"version_id,omitempty"`
	ImageDigest  string             `json:"image_digest,omitempty"`
	DeploymentID string             `json:"deployment_id,omitempty"`
	Current      *AppInspectCurrent `json:"current,omitempty"`
	Runtime      *AppInspectRuntime `json:"runtime,omitempty"`
	Route        *AppInspectRoute   `json:"route,omitempty"`
}

type SourceNegotiateResult struct {
	Missing []string `json:"missing"`
}
type VersionCreateResult struct {
	Operation string `json:"operation"`
}
type DeployResult struct {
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
	Protocol  int     `json:"protocol"`
	RequestID string  `json:"request_id"`
	OK        bool    `json:"ok"`
	Result    *Result `json:"result,omitempty"`
	Error     *Error  `json:"error,omitempty"`
}

func NewNotImplemented(requestID, action string) Response {
	return Response{Protocol: Version, RequestID: requestID, Error: &Error{
		Code: CodeNotImplemented, Message: "this command is not implemented yet",
		Details: &ErrorDetails{Action: action},
	}}
}

func NewAppResult(requestID string, app AppRecordResult) Response {
	return Response{Protocol: Version, RequestID: requestID, OK: true, Result: &Result{AppRecordResult: app}}
}

func DecodeResult(action string, result *Result) (any, error) {
	if result == nil {
		return nil, errors.New("missing result")
	}
	switch action {
	case "app.create":
		if result.ID == "" || result.Name == "" || result.Creator == "" || result.Sponsor == "" || result.CreatedAt.IsZero() {
			return nil, errors.New("invalid App result")
		}
		return result.AppRecordResult, nil
	case "app.inspect":
		if result.ID == "" || result.Name == "" || result.Creator == "" || result.Sponsor == "" || result.CreatedAt.IsZero() || result.Current == nil || result.Runtime == nil || result.Route == nil {
			return nil, errors.New("invalid app.inspect result")
		}
		return AppInspectResult{AppRecordResult: result.AppRecordResult, Current: *result.Current, Runtime: *result.Runtime, Route: *result.Route}, nil
	case "source.negotiate":
		return SourceNegotiateResult{Missing: result.Missing}, nil
	case "version.create":
		if result.Operation == "" {
			return nil, errors.New("invalid version.create result")
		}
		return VersionCreateResult{Operation: result.Operation}, nil
	case "operation.inspect":
		if result.Operation == "" || result.Action == "" {
			return nil, errors.New("invalid operation.inspect result")
		}
		return OperationInspectResult{Operation: result.Operation, Action: result.Action, Active: result.Active, Stage: result.Stage, Success: result.Success, Error: result.Error, VersionID: result.VersionID, DeploymentID: result.DeploymentID, ImageDigest: result.ImageDigest}, nil
	case "deploy":
		if result.Operation == "" {
			return nil, errors.New("invalid deploy result")
		}
		return DeployResult{Operation: result.Operation}, nil
	default:
		return nil, errors.New("unsupported action result")
	}
}

func (r Response) MarshalJSON() ([]byte, error) {
	type alias Response
	if r.Protocol != Version || r.RequestID == "" || (r.OK && r.Error != nil) || (!r.OK && r.Error == nil) || (r.OK && r.Result == nil) || (!r.OK && r.Result != nil) {
		return nil, errors.New("invalid response envelope")
	}
	return json.Marshal(alias(r))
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
	if r.BodyBytes > MaxBodyBytes {
		return protocolError("body exceeds MaxBodyBytes")
	}
	switch r.Action {
	case "source.negotiate":
		if r.BodyKind != "none" || r.BodyBytes != 0 {
			return protocolError("source.negotiate cannot have a body")
		}
	case "version.create":
		if r.BodyKind != "git-pack" {
			return protocolError("version.create requires git-pack body")
		}
	case "deploy":
		if r.BodyKind != "none" || r.BodyBytes != 0 {
			return protocolError("deploy cannot have a body")
		}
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
	case "source.negotiate":
		target = &SourceNegotiateArgs{}
	case "version.create":
		target = &VersionCreateArgs{}
	case "deploy":
		target = &DeployArgs{}
	case "operation.inspect":
		target = &OperationInspectArgs{}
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
	r.parsedArgs = target
	return nil
}

func EncodeResponse(w io.Writer, response Response) error {
	data, err := response.MarshalJSON()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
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
