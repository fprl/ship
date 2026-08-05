// Package client is Ship's pinned OpenSSH client entry point.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/source"
)

// SSHCommandPath is overridable by tests so transport tests never need a box.
var SSHCommandPath = "ssh"

const clientVersion = "ship/0.0-slice"

// Config is the explicit-flags stand-in for the future box registry. All
// fields are required because the client has no ambient target or trust data.
type Config struct {
	Target     string
	KnownHosts string
	Identity   string
}

// UsageError identifies missing connection settings as command usage errors.
type UsageError struct{ Field string }

func (e *UsageError) Error() string { return "usage: " + e.Field + " is required" }

// ManifestError identifies a client-side app.toml read or validation failure.
type ManifestError struct {
	Path  string
	Cause error
}

func (e *ManifestError) Error() string {
	if e == nil || e.Cause == nil {
		return "manifest: app.toml is invalid"
	}
	return "manifest: " + e.Path + ": " + e.Cause.Error()
}

func (e *ManifestError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ConnectionError identifies failures before a valid response envelope was
// received. SSH's trailing diagnostic is included, but no private input is.
type ConnectionError struct{ Message string }

func (e *ConnectionError) Error() string { return "connection: " + e.Message }

// EnvelopeError is a box error envelope that has not necessarily been
// rendered yet.
type EnvelopeError struct{ Response protocol.Response }

func (e *EnvelopeError) Error() string {
	if e.Response.Error == nil {
		return "box: command failed"
	}
	return "box: " + e.Response.Error.Error()
}

// Result preserves the exact response line for --json while exposing the
// typed protocol response for human rendering and exit-code decisions.
type Result struct {
	Response protocol.Response
	Raw      []byte
}

// AlreadyRenderedError marks an error whose command layer rendered its user
// facing form. run() maps its cause to an exit status without rendering it a
// second time.
type AlreadyRenderedError struct{ Cause error }

func (e *AlreadyRenderedError) Error() string {
	if e == nil || e.Cause == nil {
		return ""
	}
	return e.Cause.Error()
}

func (e *AlreadyRenderedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// OperationError identifies a terminal operation failure after the gateway
// has accepted the request.
type OperationError struct {
	Stage string
	Cause string
}

func (e *OperationError) Error() string {
	if e.Cause == "" {
		return "operation failed"
	}
	return e.Cause
}

// NewRequest constructs a bodyless protocol-v1 request.
func NewRequest(action, app string, args any) (protocol.Request, error) {
	id, err := requestID()
	if err != nil {
		return protocol.Request{}, fmt.Errorf("request id: %w", err)
	}
	return NewRequestWithID(id, action, app, args)
}

// NewRequestWithID is used when the request identity is already fixed by an
// earlier phase, as version.create's is by the upload ref it names.
func NewRequestWithID(requestID, action, app string, args any) (protocol.Request, error) {
	if args == nil {
		args = struct{}{}
	}
	argBytes, err := json.Marshal(args)
	if err != nil {
		return protocol.Request{}, fmt.Errorf("encode arguments: %w", err)
	}
	digest := sha256.Sum256(nil)
	return protocol.Request{
		Protocol: protocol.Version, RequestID: requestID, Action: action,
		App: app, Args: argBytes, BodyKind: "none", BodyBytes: 0,
		BodySHA256: hex.EncodeToString(digest[:]), ClientVersion: clientVersion,
	}, nil
}

// NewBodyRequest is retained as a source-compatibility shim for old callers.
// Body-bearing requests are no longer supported by the v0 client transport.
func NewBodyRequest(action, app string, args any, _ string, _ []byte) (protocol.Request, error) {
	return NewRequest(action, app, args)
}

// DoBody is retained as a source-compatibility shim. Use Do for the bodyless
// envelope transport; source is transferred by PushCommit.
func DoBody(ctx context.Context, cfg Config, req protocol.Request, _ []byte) (Result, error) {
	return Do(ctx, cfg, req)
}

func requestID() (string, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

// Do sends one bodyless request through the system OpenSSH binary and accepts
// exactly one strict JSON response line. No action carries a body: source
// arrives by git push (SPEC §7).
func Do(ctx context.Context, cfg Config, req protocol.Request) (Result, error) {
	if err := cfg.validate(); err != nil {
		return Result{}, err
	}
	header, err := json.Marshal(req)
	if err != nil {
		return Result{}, fmt.Errorf("encode request: %w", err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, SSHCommandPath, "-T", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+cfg.KnownHosts, "-i", cfg.Identity, cfg.Target)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, &ConnectionError{Message: "open ssh stdin: " + err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return Result{}, &ConnectionError{Message: fmt.Sprintf("ssh failed: %s", diagnostic(err, stderr.String()))}
	}
	_, writeErr := stdin.Write(append(header, '\n'))
	closeErr := stdin.Close()
	if writeErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return Result{}, &ConnectionError{Message: "write ssh request: " + writeErr.Error()}
	}
	if closeErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return Result{}, &ConnectionError{Message: "close ssh request: " + closeErr.Error()}
	}
	if err := cmd.Wait(); err != nil {
		return Result{}, &ConnectionError{Message: fmt.Sprintf("ssh failed: %s", diagnostic(err, stderr.String()))}
	}
	line, err := oneLine(stdout.Bytes())
	if err != nil {
		return Result{}, &ConnectionError{Message: err.Error()}
	}
	response, err := protocol.DecodeResponse(line)
	if err != nil {
		return Result{}, &ConnectionError{Message: "invalid gateway response: " + err.Error()}
	}
	result := Result{Response: response, Raw: append([]byte(nil), line...)}
	if !response.OK {
		return result, &EnvelopeError{Response: response}
	}
	return result, nil
}

// RunHistory sends one synchronous history read using the app in app.toml.
func RunHistory(cfg Config, repoRoot, action, version string) (Result, string, error) {
	app, err := appNameFromManifest(repoRoot)
	if err != nil {
		return Result{}, "", &ManifestError{Path: "app.toml", Cause: err}
	}
	var args any
	switch action {
	case "version.list":
		args = protocol.VersionListArgs{}
	case "version.inspect":
		args = protocol.VersionInspectArgs{Version: version}
	case "deployment.list":
		args = protocol.DeploymentListArgs{}
	default:
		return Result{}, "", fmt.Errorf("unsupported history action %q", action)
	}
	req, err := NewRequest(action, app, args)
	if err != nil {
		return Result{}, "", err
	}
	result, err := Do(context.Background(), cfg, req)
	return result, app, err
}

func appNameFromManifest(repoRoot string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repoRoot, "app.toml"))
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	app, err := manifest.ParseAppManifest(data)
	if err != nil {
		return "", err
	}
	return app.App, nil
}

var pollInterval = 2 * time.Second
var versionCreateDeadline = 15 * time.Minute
var deployDeadline = 5 * time.Minute

// RunVersionCreate pushes the committed HEAD, requests its build and waits.
func RunVersionCreate(cfg Config, repoRoot, message string, jsonOut bool, out, errOut io.Writer) error {
	_, err := runVersionCreate(cfg, repoRoot, message, jsonOut, !jsonOut, out, errOut)
	return err
}

func runVersionCreate(cfg Config, repoRoot, message string, jsonOut, showProgress bool, out, errOut io.Writer) (string, error) {
	app, err := appNameFromManifest(repoRoot)
	if err != nil {
		return "", &ManifestError{Path: "app.toml", Cause: err}
	}

	snapshot, err := source.Inspect(repoRoot)
	if err != nil {
		return "", err
	}
	sourceRequest, err := requestID()
	if err != nil {
		return "", fmt.Errorf("request id: %w", err)
	}
	// Phase one: the push. Git streams, quarantines and validates the objects,
	// then atomically creates one immutable upload ref. Until phase two is
	// accepted that ref is inert, so dying here deploys nothing.
	if err := PushCommit(context.Background(), cfg, app, snapshot, sourceRequest); err != nil {
		return "", err
	}
	// Phase two: the bodyless build request, bound to that exact ref and commit
	// and idempotent under its source request ID.
	create, err := NewRequestWithID(sourceRequest, "version.create", app,
		protocol.VersionCreateArgs{Commit: snapshot.Commit, SourceRequest: sourceRequest, Message: message})
	if err != nil {
		return "", err
	}
	created, err := Do(context.Background(), cfg, create)
	if err != nil {
		return "", renderCommandError(err, created, jsonOut, out, errOut)
	}
	value, err := protocol.DecodeResult("version.create", created.Response.Result)
	if err != nil {
		return "", err
	}
	operation := value.(protocol.VersionCreateResult).Operation

	versionID, pollErr := pollOperation(cfg, app, operation, versionCreateDeadline, showProgress, jsonOut, func(status protocol.OperationInspectResult) (string, error) {
		if !jsonOut {
			_, err := fmt.Fprintf(out, "version: %s\nimage: %s\n", status.VersionID, status.ImageDigest)
			return status.VersionID, err
		}
		return status.VersionID, nil
	}, out, errOut)
	return versionID, pollErr
}

// RunDeploy creates a Version first when version is empty, then submits and
// polls the deploy operation. JSON mode emits only the terminal deploy line
// on the successful no-argument path.
func RunDeploy(cfg Config, repoRoot, version, message string, jsonOut bool, out, errOut io.Writer) error {
	app, err := appNameFromManifest(repoRoot)
	if err != nil {
		return &ManifestError{Path: "app.toml", Cause: err}
	}
	if version == "" {
		versionOut, versionErrOut := out, errOut
		if jsonOut {
			versionOut, versionErrOut = io.Discard, io.Discard
		}
		version, err = runVersionCreate(cfg, repoRoot, message, false, !jsonOut, versionOut, versionErrOut)
		if err != nil {
			return err
		}
	}
	return runDeployment(cfg, app, "deploy", protocol.DeployArgs{Version: version}, jsonOut, out, errOut)
}

// RunRollback submits a rollback for the App in app.toml and polls its long
// operation to completion.
func RunRollback(cfg Config, repoRoot string, jsonOut bool, out, errOut io.Writer) error {
	app, err := appNameFromManifest(repoRoot)
	if err != nil {
		return &ManifestError{Path: "app.toml", Cause: err}
	}
	return runDeployment(cfg, app, "rollback", protocol.RollbackArgs{}, jsonOut, out, errOut)
}

func runDeployment(cfg Config, app, action string, args any, jsonOut bool, out, errOut io.Writer) error {
	req, err := NewRequest(action, app, args)
	if err != nil {
		return err
	}
	created, err := Do(context.Background(), cfg, req)
	if err != nil {
		return renderCommandError(err, created, jsonOut, out, errOut)
	}
	value, err := protocol.DecodeResult(action, created.Response.Result)
	if err != nil {
		return err
	}
	var operation string
	switch result := value.(type) {
	case protocol.DeployResult:
		operation = result.Operation
	case protocol.RollbackResult:
		operation = result.Operation
	default:
		return fmt.Errorf("invalid %s result", action)
	}
	_, pollErr := pollOperation(cfg, app, operation, deployDeadline, !jsonOut, jsonOut, func(status protocol.OperationInspectResult) (string, error) {
		if jsonOut {
			return "", nil
		}
		_, err := fmt.Fprintf(out, "deployment: %s\nversion: %s\nimage: %s\n", status.DeploymentID, status.VersionID, status.ImageDigest)
		return "", err
	}, out, errOut)
	return pollErr
}

func pollOperation(cfg Config, app, operation string, timeout time.Duration, showProgress, jsonOut bool, onSuccess func(protocol.OperationInspectResult) (string, error), out, errOut io.Writer) (string, error) {
	deadline := time.Now().Add(timeout)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var lastStage string
	for {
		inspect, err := operationInspect(ctx, cfg, app, operation)
		if err != nil {
			return "", renderCommandError(err, inspect, jsonOut, out, errOut)
		}
		value, err := protocol.DecodeResult("operation.inspect", inspect.Response.Result)
		if err != nil {
			return "", err
		}
		status := value.(protocol.OperationInspectResult)
		if showProgress && status.Stage != "" && status.Stage != lastStage {
			if _, err := fmt.Fprintf(out, "%s\n", status.Stage); err != nil {
				return "", err
			}
			lastStage = status.Stage
		}
		if !status.Active {
			if jsonOut {
				if _, err := fmt.Fprintf(out, "%s\n", inspect.Raw); err != nil {
					return "", err
				}
				if status.Success == nil || !*status.Success {
					cause := "operation failed"
					if status.Error != nil {
						cause = status.Error.Error()
					}
					return "", &AlreadyRenderedError{Cause: &OperationError{Stage: status.Stage, Cause: cause}}
				}
				return onSuccess(status)
			}
			if status.Success != nil && *status.Success {
				return onSuccess(status)
			}
			cause := "operation failed"
			if status.Error != nil {
				cause = status.Error.Error()
			}
			if _, err := fmt.Fprintf(errOut, "%s\n", formatOperationFailure(status.Stage, status.Error, cause)); err != nil {
				return "", err
			}
			return "", &AlreadyRenderedError{Cause: &OperationError{Stage: status.Stage, Cause: cause}}
		}
		wait := pollInterval
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait <= 0 {
			return "", fmt.Errorf("operation %s timed out", operation)
		}
		time.Sleep(wait)
	}
}

func renderCommandError(err error, result Result, jsonOut bool, out, errOut io.Writer) error {
	var envelope *EnvelopeError
	if !errors.As(err, &envelope) {
		return err
	}
	if jsonOut {
		if _, writeErr := fmt.Fprintf(out, "%s\n", result.Raw); writeErr != nil {
			return writeErr
		}
	} else if envelope.Response.Error != nil {
		if _, writeErr := fmt.Fprintln(errOut, formatEnvelopeError(envelope.Response.Error)); writeErr != nil {
			return writeErr
		}
	}
	return &AlreadyRenderedError{Cause: err}
}

func formatEnvelopeError(value *protocol.Error) string {
	message := value.Error()
	if value.Details != nil && value.Details.Action != "" {
		message += "\ndetails: action=" + value.Details.Action
	}
	return message
}

func formatOperationFailure(stage string, value *protocol.Error, fallback string) string {
	message := fallback
	if value != nil {
		message = formatEnvelopeError(value)
	}
	if stage != "" {
		message += "\nstage: " + stage
	}
	return message
}

func operationInspect(ctx context.Context, cfg Config, app, operation string) (Result, error) {
	req, err := NewRequest("operation.inspect", app, protocol.OperationInspectArgs{Operation: operation})
	if err != nil {
		return Result{}, err
	}
	return Do(ctx, cfg, req)
}

func (c Config) validate() error {
	if c.Target == "" {
		return &UsageError{Field: "--target (or SHIP_TARGET)"}
	}
	if c.KnownHosts == "" {
		return &UsageError{Field: "--known-hosts (or SHIP_KNOWN_HOSTS)"}
	}
	if c.Identity == "" {
		return &UsageError{Field: "--identity (or SHIP_IDENTITY)"}
	}
	return nil
}

func diagnostic(runErr error, stderr string) string {
	tail := strings.TrimSpace(stderr)
	if len(tail) > 512 {
		tail = tail[len(tail)-512:]
	}
	if tail != "" {
		return tail
	}
	return runErr.Error()
}

func oneLine(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("gateway returned no response")
	}
	if data[len(data)-1] != '\n' {
		return nil, errors.New("gateway response was not newline terminated")
	}
	line := bytes.TrimSuffix(data, []byte{'\n'})
	if len(line) == 0 || bytes.Contains(line, []byte{'\n'}) {
		return nil, errors.New("gateway returned more than one response line")
	}
	return line, nil
}
