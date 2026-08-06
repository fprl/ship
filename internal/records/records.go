// Package records owns Ship's small, strict, box-authored JSON records.
package records

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"ship/internal/protocol"
)

var (
	ErrAlreadyExists = errors.New("record already exists")
	ErrInvalidID     = errors.New("invalid record ID")
)

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

type App struct {
	Schema    int                `json:"schema"`
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	CreatedAt protocol.Timestamp `json:"created_at"`
	Creator   string             `json:"creator"`
	Sponsor   string             `json:"sponsor"`
}

type Member struct {
	Schema                int                `json:"schema"`
	ID                    string             `json:"id"`
	Name                  string             `json:"name"`
	Role                  string             `json:"role"`
	CreatedAt             protocol.Timestamp `json:"created_at"`
	PublicKeyFingerprints []string           `json:"public_key_fingerprints"`
}

func validSlug(s string) bool { return slugPattern.MatchString(s) }

func AppID(name string) string {
	if !validSlug(name) {
		return ""
	}
	return "a_" + name
}

func MemberID(name string) string {
	if !validSlug(name) {
		return ""
	}
	return "m_" + name
}

func validateID(id, prefix string) (string, error) {
	if !strings.HasPrefix(id, prefix) || !validSlug(strings.TrimPrefix(id, prefix)) {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return strings.TrimPrefix(id, prefix), nil
}

func validateTime(t protocol.Timestamp) error {
	if t.IsZero() || t.Location() != time.UTC || t.Nanosecond() == 0 {
		return errors.New("created_at must be UTC RFC 3339 with fractional seconds")
	}
	return nil
}

func validateApp(a App) error {
	name, err := validateID(a.ID, "a_")
	if err != nil || a.Name != name || AppID(a.Name) != a.ID {
		return fmt.Errorf("invalid App identity: id=%q name=%q", a.ID, a.Name)
	}
	if a.Schema != 1 {
		return fmt.Errorf("schema must equal 1")
	}
	if err := validateTime(a.CreatedAt); err != nil {
		return err
	}
	if _, err := validateID(a.Creator, "m_"); err != nil {
		return fmt.Errorf("invalid creator: %w", err)
	}
	if _, err := validateID(a.Sponsor, "m_"); err != nil {
		return fmt.Errorf("invalid sponsor: %w", err)
	}
	return nil
}

func validateMember(m Member) error {
	name, err := validateID(m.ID, "m_")
	if err != nil || m.Name != name || MemberID(m.Name) != m.ID {
		return fmt.Errorf("invalid Member identity: id=%q name=%q", m.ID, m.Name)
	}
	if m.Schema != 1 {
		return fmt.Errorf("schema must equal 1")
	}
	if err := validateTime(m.CreatedAt); err != nil {
		return err
	}
	if m.Role != "owner" {
		return fmt.Errorf("role must be owner")
	}
	for _, fp := range m.PublicKeyFingerprints {
		if !strings.HasPrefix(fp, "SHA256:") {
			return fmt.Errorf("invalid public key fingerprint")
		}
		if _, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(fp, "SHA256:")); err != nil {
			return fmt.Errorf("invalid public key fingerprint: %w", err)
		}
	}
	return nil
}

func encodeRecord(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func strictDecode(data []byte, dst any) error {
	if err := duplicateScan(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON record: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON input")
		}
		return fmt.Errorf("trailing JSON input: %w", err)
	}
	return nil
}

// duplicateScan walks every JSON object and rejects repeated names, including nested ones.
func duplicateScan(data []byte) error {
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
				ks, ok := key.(string)
				if !ok {
					return errors.New("invalid object key")
				}
				if seen[ks] {
					return fmt.Errorf("duplicate JSON object key %q", ks)
				}
				seen[ks] = true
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
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if err := walk(tok); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON input")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func readRecord(path string, dst any, validate func() error) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := strictDecode(data, dst); err != nil {
		return err
	}
	return validate()
}

func LoadApp(root, name string) (App, error) {
	var a App
	if !validSlug(name) {
		return a, fmt.Errorf("invalid App name %q", name)
	}
	err := readRecord(filepath.Join(root, "apps", "a_"+name, "app.json"), &a, func() error { return validateApp(a) })
	return a, err
}

// ListApps returns every strictly readable App record, in ID order.
func ListApps(root string) ([]App, error) {
	entries, err := os.ReadDir(filepath.Join(root, "apps"))
	if os.IsNotExist(err) {
		return []App{}, nil
	}
	if err != nil {
		return nil, err
	}
	apps := make([]App, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name, err := validateID(entry.Name(), "a_")
		if err != nil {
			return nil, fmt.Errorf("invalid App directory %q: %w", entry.Name(), err)
		}
		a, err := LoadApp(root, name)
		if err != nil {
			return nil, err
		}
		apps = append(apps, a)
	}
	return apps, nil
}

func LoadMember(root, id string) (Member, error) {
	var m Member
	name, err := validateID(id, "m_")
	if err != nil {
		return m, err
	}
	err = readRecord(filepath.Join(root, "members", id, "member.json"), &m, func() error {
		if m.Name != name {
			return fmt.Errorf("member ID/name mismatch")
		}
		return validateMember(m)
	})
	return m, err
}

func CreateApp(root string, a App) error {
	if err := validateApp(a); err != nil {
		return err
	}
	return WithAppLock(root, a.ID, func() error {
		data, err := encodeRecord(a)
		if err != nil {
			return err
		}
		return publishRecordDir(filepath.Join(root, "apps"), a.ID, map[string][]byte{"app.json": data})
	})
}

func CreateMember(root string, m Member) error {
	if err := validateMember(m); err != nil {
		return err
	}
	data, err := encodeRecord(m)
	if err != nil {
		return err
	}
	return publishRecordDir(filepath.Join(root, "members"), m.ID, map[string][]byte{"member.json": data})
}

func publishRecordDir(parent, name string, files map[string][]byte) error {
	if err := ensureDir(parent); err != nil {
		return err
	}
	dest := filepath.Join(parent, name)
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%w: %s", ErrAlreadyExists, dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".tmp-")
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for file, data := range files {
		if err := ensureDir(filepath.Dir(filepath.Join(tmp, file))); err != nil {
			return err
		}
		if err := writeFileSync(filepath.Join(tmp, file), data, 0600); err != nil {
			return err
		}
	}
	if err := SyncTree(tmp); err != nil {
		return err
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%w: %s", ErrAlreadyExists, dest)
	}
	if err := os.Rename(tmp, dest); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%w: %s", ErrAlreadyExists, dest)
		}
		return err
	}
	return SyncDir(parent)
}

func ensureDir(path string) error { return os.MkdirAll(path, 0700) }

func writeFileSync(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

// SyncDir flushes a directory's entry updates to stable storage.
func SyncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// SyncTree flushes every file and directory below path to stable storage.
func SyncTree(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(path, e.Name())
		if e.IsDir() {
			if err := SyncTree(p); err != nil {
				return err
			}
		} else {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			err = f.Sync()
			_ = f.Close()
			if err != nil {
				return err
			}
		}
	}
	return SyncDir(path)
}

// WriteImmutableFile publishes one file without replacing an existing path.
func WriteImmutableFile(path string, data []byte) error { return publishFile(path, data, false) }

func publishFile(path string, data []byte, replace bool) error {
	parent := filepath.Dir(path)
	if err := ensureDir(parent); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if !replace {
		if _, err = os.Stat(path); err == nil {
			return fmt.Errorf("%w: %s", ErrAlreadyExists, path)
		} else if !os.IsNotExist(err) {
			return err
		}
		// Linking the sibling inode is an atomic no-replace publication on
		// filesystems supported by the target platforms.
		if err = os.Link(tmpPath, path); err != nil {
			if os.IsExist(err) {
				return fmt.Errorf("%w: %s", ErrAlreadyExists, path)
			}
			return err
		}
		if err = SyncDir(parent); err != nil {
			return err
		}
		return nil
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	return SyncDir(parent)
}

// WriteMutableRef atomically replaces a product-managed mutable reference.
func WriteMutableRef(path string, data []byte) error { return publishFile(path, data, true) }

func withLock(path string, fn func() error) error {
	if fn == nil {
		return errors.New("nil lock callback")
	}
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return fn()
}

func WithAppLock(root, appID string, fn func() error) error {
	if _, err := validateID(appID, "a_"); err != nil {
		return err
	}
	return withLock(filepath.Join(root, "locks", "app-"+appID), fn)
}
func WithEdgeLock(root string, fn func() error) error {
	return withLock(filepath.Join(root, "locks", "edge"), fn)
}
