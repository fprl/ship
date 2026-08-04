package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
)

func validRequest(body string) []byte {
	h := sha256.Sum256([]byte(body))
	return []byte(`{"protocol":1,"request_id":"r1","action":"app.create","app":"demo","args":{"name":"demo"},"body_kind":"none","body_bytes":` +
		itoa(len(body)) + `,"body_sha256":"` + hex.EncodeToString(h[:]) + `","client_version":"test"}` + "\n" + body)
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func TestRequestRoundTrip(t *testing.T) {
	req, body, err := DecodeRequest(validRequest("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if req.Action != "app.create" || string(body) != "payload" {
		t.Fatalf("decoded request = %#v, %q", req, body)
	}
	args, ok := req.TypedArgs().(*AppCreateArgs)
	if !ok || args.Name != "demo" {
		t.Fatalf("typed args = %#v", req.TypedArgs())
	}
}

func TestRequestRejectsUnknownField(t *testing.T) {
	data := bytes.Replace(validRequest(""), []byte(`"client_version":"test"`), []byte(`"client_version":"test","extra":1`), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsTrailingHeaderJSON(t *testing.T) {
	data := bytes.Replace(validRequest(""), []byte("}\n"), []byte("} {}\n"), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsBodyLengthAndDigestMismatch(t *testing.T) {
	data := validRequest("payload")
	data = bytes.Replace(data, []byte(`"body_bytes":7`), []byte(`"body_bytes":6`), 1)
	assertCode(t, data, CodeProtocolViolation)
	data = validRequest("payload")
	data = bytes.Replace(data, []byte("payload"), []byte("changed"), 1)
	assertCode(t, data, CodeProtocolViolation)
}

func TestRequestRejectsOversizedHeader(t *testing.T) {
	data := append([]byte(`{"protocol":1,"request_id":"r1","action":"app.create","app":"demo","args":{"name":"demo"},"body_kind":"none","body_bytes":0,"body_sha256":"`), bytes.Repeat([]byte("a"), MaxHeaderBytes)...)
	data = append(data, []byte(`","client_version":"test"}`+"\n")...)
	assertCode(t, data, CodeProtocolViolation)
}

func TestErrorEnvelopeJSONShape(t *testing.T) {
	var out bytes.Buffer
	if err := EncodeResponse(&out, NewNotImplemented("r1", "app.create")); err != nil {
		t.Fatal(err)
	}
	want := `{"protocol":1,"request_id":"r1","ok":false,"error":{"code":"not_implemented","message":"this command is not implemented yet","details":{"action":"app.create"}}}` + "\n"
	if out.String() != want {
		t.Fatalf("response = %q, want %q", out.String(), want)
	}
}

func assertCode(t *testing.T, data []byte, code string) {
	t.Helper()
	_, _, err := DecodeRequest(data)
	if err == nil {
		t.Fatal("DecodeRequest unexpectedly succeeded")
	}
	e, ok := err.(*Error)
	if !ok || e.Code != code {
		t.Fatalf("error = %#v, want code %q", err, code)
	}
}
