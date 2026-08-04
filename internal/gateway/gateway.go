// Package gateway implements the box-side forced-command entry points.
package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"ship/internal/protocol"
	"ship/internal/records"
)

const defaultStorageRoot = "/var/lib/ship"
const maxGatewayInput = protocol.MaxHeaderBytes + 4096

var authorizedKeysFile = "/etc/ship/authorized_keys"

// Run reads one bounded request and writes exactly one response line. The
// SHIP_STORAGE_ROOT override exists only for tests; production defaults to
// /var/lib/ship.
func Run(identityID string, stdin io.Reader, stdout io.Writer) error {
	root := storageRoot()
	data, err := readBounded(stdin, maxGatewayInput)
	if err != nil {
		return protocol.EncodeResponse(stdout, failure("unknown", protocol.CodeProtocolViolation, "invalid request"))
	}
	req, _, err := protocol.DecodeRequest(data)
	if err != nil {
		return protocol.EncodeResponse(stdout, failure("unknown", errorCode(err), safeError(err)))
	}
	// Authorization is deliberately before action dispatch and all writes.
	member, err := records.LoadMember(root, identityID)
	if err != nil || member.Role != "owner" {
		return protocol.EncodeResponse(stdout, failure(req.RequestID, protocol.CodeUnauthorized, "identity is not authorized"))
	}

	response := dispatch(root, member, req)
	return protocol.EncodeResponse(stdout, response)
}

func storageRoot() string {
	if root := os.Getenv("SHIP_STORAGE_ROOT"); root != "" {
		return root
	}
	return defaultStorageRoot
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New("request is too large")
	}
	return b, nil
}

func dispatch(root string, member records.Member, req protocol.Request) protocol.Response {
	switch req.Action {
	case "app.create":
		args := req.TypedArgs().(*protocol.AppCreateArgs)
		if records.AppID(args.Name) == "" {
			return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
		}
		now := time.Now().UTC()
		a := records.App{Schema: 1, ID: records.AppID(args.Name), Name: args.Name, CreatedAt: now, Creator: member.ID, Sponsor: member.ID}
		if err := records.CreateApp(root, a); err != nil {
			if errors.Is(err, records.ErrAlreadyExists) {
				return failure(req.RequestID, protocol.CodeAlreadyExists, "App already exists")
			}
			return failure(req.RequestID, protocol.CodeProtocolViolation, "could not create App")
		}
		return protocol.NewAppResult(req.RequestID, protocol.AppRecordResult{ID: a.ID, Name: a.Name, CreatedAt: a.CreatedAt, Creator: a.Creator, Sponsor: a.Sponsor})
	case "app.inspect":
		args := req.TypedArgs().(*protocol.AppInspectArgs)
		a, err := records.LoadApp(root, args.Name)
		if err != nil {
			if os.IsNotExist(err) {
				return failure(req.RequestID, protocol.CodeNotFound, "App not found")
			}
			if records.AppID(args.Name) == "" {
				return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
			}
			return failure(req.RequestID, protocol.CodeNotFound, "App not found")
		}
		return protocol.NewAppResult(req.RequestID, protocol.AppRecordResult{ID: a.ID, Name: a.Name, CreatedAt: a.CreatedAt, Creator: a.Creator, Sponsor: a.Sponsor})
	case "version.create", "deploy", "operation.inspect":
		return protocol.NewNotImplemented(req.RequestID, req.Action)
	default:
		return failure(req.RequestID, protocol.CodeUnsupported, "action is not supported")
	}
}

func failure(requestID, code, message string) protocol.Response {
	return protocol.Response{Protocol: protocol.Version, RequestID: requestID, Error: &protocol.Error{Code: code, Message: message}}
}

func errorCode(err error) string {
	if e, ok := err.(*protocol.Error); ok {
		return e.Code
	}
	return protocol.CodeProtocolViolation
}

func safeError(err error) string {
	if e, ok := err.(*protocol.Error); ok {
		return e.Message
	}
	return "invalid request"
}

// Bootstrap creates the first owner and replaces Ship's product key file.
// It is an internal local command, intentionally outside gateway authority.
func Bootstrap(slug string, stdin io.Reader, stdout io.Writer) error {
	id := records.MemberID(slug)
	if id == "" {
		return errors.New("invalid member slug")
	}
	line, err := onePublicKeyLine(stdin)
	if err != nil {
		return err
	}
	typ, encoded, blob, err := parsePublicKey(line)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(blob)
	fingerprint := "SHA256:" + base64.RawStdEncoding.EncodeToString(hash[:])
	root := storageRoot()
	m := records.Member{Schema: 1, ID: id, Name: slug, Role: "owner", CreatedAt: time.Now().UTC(), PublicKeyFingerprints: []string{fingerprint}}
	if err := records.CreateMember(root, m); err != nil {
		if errors.Is(err, records.ErrAlreadyExists) {
			return fmt.Errorf("member %s already exists", id)
		}
		return err
	}
	authorized := fmt.Sprintf("restrict,command=\"ship _gateway %s\" %s %s\n", id, typ, encoded)
	if err := records.WriteMutableRef(authorizedKeysFile, []byte(authorized)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "member=%s fingerprint=%s\n", id, fingerprint)
	return err
}

func onePublicKeyLine(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, 16*1024+1))
	if err != nil || len(data) > 16*1024 {
		return nil, errors.New("invalid public key")
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	if len(data) == 0 || bytes.Contains(data, []byte("\n")) || bytes.Contains(data, []byte("\r")) {
		return nil, errors.New("invalid public key")
	}
	return data, nil
}

func parsePublicKey(line []byte) (string, string, []byte, error) {
	fields := strings.Fields(string(line))
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "ssh-") && !strings.HasPrefix(fields[0], "ecdsa-") {
		return "", "", nil, errors.New("invalid public key")
	}
	typ, encoded := fields[0], fields[1]
	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		blob, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil || len(blob) < 4 {
		return "", "", nil, errors.New("invalid public key")
	}
	if (typ != "ssh-ed25519" && typ != "ssh-rsa") && !strings.HasPrefix(typ, "ecdsa-") {
		return "", "", nil, errors.New("invalid public key")
	}
	length := int(blob[0])<<24 | int(blob[1])<<16 | int(blob[2])<<8 | int(blob[3])
	if length != len(typ) || length < 1 || len(blob) < 4+length || string(blob[4:4+length]) != typ {
		return "", "", nil, errors.New("invalid public key")
	}
	return typ, encoded, blob, nil
}
