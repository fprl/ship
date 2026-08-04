package protocol

import (
	"encoding/json"
	"errors"
	"time"
)

const timestampLayout = "2006-01-02T15:04:05.000000000Z07:00"

// Timestamp is Ship's canonical JSON representation of an instant.
// Its wire form is always UTC RFC 3339 with exactly nine fractional digits.
type Timestamp struct {
	time.Time
}

func NewTimestamp(t time.Time) Timestamp { return Timestamp{Time: t.UTC()} }

func (t Timestamp) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.UTC().Format(timestampLayout))
}

func (t *Timestamp) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return errors.New("timestamp must be a JSON string")
	}
	parsed, err := time.Parse(timestampLayout, value)
	if err != nil || value != parsed.UTC().Format(timestampLayout) {
		return errors.New("timestamp must use UTC RFC 3339 with exactly 9 fractional digits")
	}
	t.Time = parsed.UTC()
	return nil
}
