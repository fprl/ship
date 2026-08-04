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
	"os/exec"
	"strings"

	"ship/internal/protocol"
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

// ConnectionError identifies failures before a valid response envelope was
// received. SSH's trailing diagnostic is included, but no private input is.
type ConnectionError struct{ Message string }

func (e *ConnectionError) Error() string { return "connection: " + e.Message }

// EnvelopeError lets the CLI map a box error envelope to exit status 1.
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

// NewRequest constructs a bodyless protocol-v1 request.
func NewRequest(action, app string, args any) (protocol.Request, error) {
	requestID, err := requestID()
	if err != nil {
		return protocol.Request{}, fmt.Errorf("request id: %w", err)
	}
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

func requestID() (string, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

// Do sends one request through the system OpenSSH binary and accepts exactly
// one strict JSON response line.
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
	cmd.Stdin = bytes.NewReader(append(header, '\n'))
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return Result{}, &ConnectionError{Message: fmt.Sprintf("ssh failed: %s", diagnostic(err, stderr.String()))}
	}
	line, err := oneLine(stdout.Bytes())
	if err != nil {
		return Result{}, &ConnectionError{Message: err.Error()}
	}
	response, err := decodeResponse(line)
	if err != nil {
		return Result{}, &ConnectionError{Message: "invalid gateway response: " + err.Error()}
	}
	result := Result{Response: response, Raw: append([]byte(nil), line...)}
	if !response.OK {
		return result, &EnvelopeError{Response: response}
	}
	return result, nil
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

func decodeResponse(line []byte) (protocol.Response, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var response protocol.Response
	if err := dec.Decode(&response); err != nil {
		return protocol.Response{}, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return protocol.Response{}, errors.New("trailing JSON input")
	}
	if response.Protocol != protocol.Version || response.RequestID == "" || (response.OK && response.Result == nil) || (response.OK && response.Error != nil) || (!response.OK && response.Error == nil) || (!response.OK && response.Result != nil) {
		return protocol.Response{}, errors.New("invalid response envelope")
	}
	return response, nil
}
