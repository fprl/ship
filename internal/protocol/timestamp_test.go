package protocol

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTimestampRoundTripAndStrictWireFormat(t *testing.T) {
	instant := time.Date(2026, 8, 4, 12, 0, 0, 123456780, time.UTC)
	original := NewTimestamp(instant)
	wire, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if string(wire) != `"2026-08-04T12:00:00.123456780Z"` {
		t.Fatalf("wire timestamp = %s", wire)
	}
	var decoded Timestamp
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Equal(instant) {
		t.Fatalf("round trip = %v, want %v", decoded.Time, instant)
	}

	for _, input := range []string{
		`"2026-08-04T12:00:00.12345678Z"`,
		`"2026-08-04T12:00:00.123456780+00:00"`,
		`"2026-08-04T12:00:00.123456780"`,
		`"2026-08-04T12:00:00.123456780Z" {}`,
	} {
		var value Timestamp
		if err := json.Unmarshal([]byte(input), &value); err == nil {
			t.Errorf("accepted non-canonical timestamp %s", input)
		}
	}
}
