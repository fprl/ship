// Package manifest parses the small, human-authored TOML surfaces used by the
// Version slice. It has no filesystem or box-policy dependencies.
package manifest

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

type CommandKind string

const (
	CommandImageDefault CommandKind = "image-default"
	CommandShell        CommandKind = "shell"
	CommandExec         CommandKind = "exec"
)

type Command struct {
	Kind  CommandKind
	Shell string
	Args  []string
}

type Limits struct {
	Memory string
	CPU    float64
}

type Healthcheck struct{ HTTP string }

type Process struct {
	Name        string
	Command     Command
	Port        *int
	Limits      *Limits
	Healthcheck *Healthcheck
}

// Manifest is the resolved slice surface. The default production Route is
// intentionally not included: the box resolves host <app>.<box-domain> and
// path / after reading this manifest.
type Manifest struct {
	App       string
	Box       string
	Processes []Process
	Vars      map[string]string
}

type BoxConfig struct {
	StorageRoot string
	// Domain is deliberately configured in box.toml for this packet. The
	// choice is to be promoted to SPEC §4.2 when the vertical slice closes.
	Domain              string
	DefaultLimits       *Limits
	AdminSocket         string
	RetentionVersions   int
	RetentionParentsFor time.Duration
}

type FieldError struct {
	Field   string
	Message string
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

type ValidationError struct{ Errors []FieldError }

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Errors))
	for i := range e.Errors {
		parts[i] = e.Errors[i].Error()
	}
	return "invalid configuration: " + strings.Join(parts, "; ")
}

var (
	slugRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	varRE  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	memRE  = regexp.MustCompile(`^[1-9][0-9]*(?:[bBkKmMgGtTpPeE](?:[iI][bB]|[bB])?)$`)
)

func ParseAppManifest(data []byte) (Manifest, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return Manifest{}, fmt.Errorf("invalid TOML: %w", err)
	}
	v := validator{}
	known := map[string]bool{"app": true, "box": true, "processes": true, "vars": true, "webhook": true, "version_urls": true, "routes": true, "bindings": true}
	checkTop(raw, known, &v)
	m := Manifest{Vars: map[string]string{}}
	m.App = stringValue(raw["app"], "app", &v)
	if m.App == "" {
		v.add("app", "is required")
	} else if !slugRE.MatchString(m.App) {
		v.add("app", "must be a lowercase slug")
	}
	m.Box = stringValue(raw["box"], "box", &v)
	if m.Box == "" {
		v.add("box", "is required and must be non-empty")
	}
	if _, ok := raw["processes"]; ok {
		m.Processes = parseProcesses(raw["processes"], &v)
	} else {
		m.Processes = []Process{{Name: "web", Command: Command{Kind: CommandImageDefault}}}
	}
	if vars, ok := raw["vars"]; ok {
		parseVars(vars, m.Vars, &v)
	}
	if e := v.err(); e != nil {
		return Manifest{}, e
	}
	return m, nil
}

func ParseBoxConfig(data []byte) (BoxConfig, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return BoxConfig{}, fmt.Errorf("invalid TOML: %w", err)
	}
	v := validator{}
	known := map[string]bool{"storage_root": true, "domain": true, "default_limits": true, "edge": true, "webhook": true, "retention": true, "backup": true}
	checkTop(raw, known, &v)
	c := BoxConfig{StorageRoot: "/var/lib/ship", AdminSocket: "/run/caddy/admin.sock", RetentionVersions: 10, RetentionParentsFor: 24 * time.Hour}
	if x, ok := raw["storage_root"]; ok {
		c.StorageRoot = stringValue(x, "storage_root", &v)
		if c.StorageRoot == "" {
			v.add("storage_root", "must be non-empty")
		}
	}
	c.Domain = stringValue(raw["domain"], "domain", &v)
	if c.Domain == "" {
		v.add("domain", "is required")
	} else if n, err := hostname(c.Domain); err != nil {
		v.add("domain", err.Error())
	} else {
		c.Domain = n
	}
	if x, ok := raw["default_limits"]; ok {
		c.DefaultLimits = parseLimits(x, "default_limits", &v)
	}
	if x, ok := raw["edge"]; ok {
		parseEdge(x, &c, &v)
	}
	if x, ok := raw["retention"]; ok {
		parseRetention(x, &c, &v)
	}
	if e := v.err(); e != nil {
		return BoxConfig{}, e
	}
	return c, nil
}

type validator struct{ errors []FieldError }

func (v *validator) add(field, msg string) { v.errors = append(v.errors, FieldError{field, msg}) }
func (v *validator) err() error {
	if len(v.errors) == 0 {
		return nil
	}
	sort.SliceStable(v.errors, func(i, j int) bool { return v.errors[i].Field < v.errors[j].Field })
	return &ValidationError{Errors: v.errors}
}

func checkTop(raw map[string]any, known map[string]bool, v *validator) {
	for k := range raw {
		if !known[k] {
			v.add(k, "unknown field")
		}
	}
	for _, k := range []string{"webhook", "version_urls", "routes", "bindings", "backup"} {
		if _, ok := raw[k]; ok {
			v.add(k, "unsupported in this slice")
		}
	}
}

func parseRetention(x any, c *BoxConfig, v *validator) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("retention", "must be a table")
		return
	}
	for k := range m {
		if k != "versions" && k != "parents_for" {
			v.add("retention."+k, "unknown field")
		}
	}
	if x, ok := m["versions"]; ok {
		n, valid := integer(x)
		if !valid {
			v.add("retention.versions", "must be an integer")
		} else if n <= 0 {
			v.add("retention.versions", "must be positive")
		} else {
			c.RetentionVersions = n
		}
	}
	if x, ok := m["parents_for"]; ok {
		s := stringValue(x, "retention.parents_for", v)
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			v.add("retention.parents_for", "must be a positive duration")
		} else {
			c.RetentionParentsFor = d
		}
	}
}

func stringValue(x any, field string, v *validator) string {
	s, ok := x.(string)
	if !ok && x != nil {
		v.add(field, "must be a string")
	}
	return s
}

func parseProcesses(x any, v *validator) []Process {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("processes", "must be a table")
		return nil
	}
	if len(m) != 1 {
		v.add("processes", "must contain exactly one process entry")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return nil
	}
	processes := make([]Process, 0, len(keys))
	for _, name := range keys {
		candidate := Process{Name: name, Command: Command{Kind: CommandImageDefault}}
		parseProcessEntry(name, m[name], &candidate, v)
		processes = append(processes, candidate)
	}
	return processes
}

func parseProcessEntry(name string, x any, p *Process, v *validator) {
	if !slugRE.MatchString(name) {
		v.add("processes."+name, "process name must be a lowercase slug")
	}
	entry, ok := x.(map[string]any)
	if !ok {
		v.add("processes."+name, "must be a table")
		return
	}
	base := "processes." + name
	for k := range entry {
		if k != "command" && k != "port" && k != "limits" && k != "healthcheck" && k != "preview" {
			v.add(base+"."+k, "unknown field")
		}
	}
	if _, ok := entry["preview"]; ok {
		v.add(base+".preview", "unsupported in this slice")
	}
	if x, ok := entry["command"]; ok {
		parseCommand(x, p, base+".command", v)
	}
	if x, ok := entry["port"]; ok {
		if n, ok := integer(x); !ok {
			v.add(base+".port", "must be an integer")
		} else if n < 1 || n > 65535 {
			v.add(base+".port", "must be between 1 and 65535")
		} else {
			p.Port = &n
		}
	}
	if x, ok := entry["limits"]; ok {
		p.Limits = parseLimits(x, base+".limits", v)
	}
	if x, ok := entry["healthcheck"]; ok {
		p.Healthcheck = parseHealthcheck(x, base+".healthcheck", v)
	}
}

func parseCommand(x any, p *Process, field string, v *validator) {
	switch c := x.(type) {
	case string:
		p.Command = Command{Kind: CommandShell, Shell: c}
	case []any:
		args := make([]string, len(c))
		for i, a := range c {
			var ok bool
			args[i], ok = a.(string)
			if !ok {
				v.add(field, "exec command must contain only strings")
				return
			}
		}
		p.Command = Command{Kind: CommandExec, Args: args}
	default:
		v.add(field, "must be a string or string array")
	}
}

func parseLimits(x any, field string, v *validator) *Limits {
	m, ok := x.(map[string]any)
	if !ok {
		v.add(field, "must be a table")
		return nil
	}
	l := &Limits{}
	for k := range m {
		if k != "memory" && k != "cpu" {
			v.add(field+"."+k, "unknown field")
		}
	}
	if x, ok := m["memory"]; ok {
		l.Memory = stringValue(x, field+".memory", v)
		if l.Memory != "" && !memRE.MatchString(l.Memory) {
			v.add(field+".memory", "must be a positive OCI memory value")
		}
	}
	if x, ok := m["cpu"]; ok {
		n, ok := number(x)
		if !ok || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			v.add(field+".cpu", "must be a positive number")
		} else {
			l.CPU = n
		}
	}
	return l
}

func parseHealthcheck(x any, field string, v *validator) *Healthcheck {
	m, ok := x.(map[string]any)
	if !ok {
		v.add(field, "must be a table")
		return nil
	}
	h := &Healthcheck{}
	for k := range m {
		if k != "http" && k != "command" {
			v.add(field+"."+k, "unknown field")
		}
	}
	if _, ok := m["command"]; ok {
		v.add(field+".command", "unsupported in this slice")
	}
	if x, ok := m["http"]; ok {
		h.HTTP = stringValue(x, field+".http", v)
		if h.HTTP != "" && (!strings.HasPrefix(h.HTTP, "/") || !utf8.ValidString(h.HTTP)) {
			v.add(field+".http", "must be an absolute path beginning with /")
		}
	}
	return h
}

func parseVars(x any, out map[string]string, v *validator) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("vars", "must be a table")
		return
	}
	for k, x := range m {
		if !varRE.MatchString(k) {
			v.add("vars."+k, "invalid environment name")
		}
		s := stringValue(x, "vars."+k, v)
		if s == "@secret" {
			v.add("vars."+k, "@secret is unsupported in this slice")
		}
		if _, exists := out[k]; exists {
			v.add("vars."+k, "duplicate variable")
		}
		out[k] = s
	}
}

func parseEdge(x any, c *BoxConfig, v *validator) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("edge", "must be a table")
		return
	}
	for k := range m {
		if k != "admin_socket" {
			v.add("edge."+k, "unknown field")
		}
	}
	if x, ok := m["admin_socket"]; ok {
		c.AdminSocket = stringValue(x, "edge.admin_socket", v)
		if c.AdminSocket == "" || !strings.HasPrefix(c.AdminSocket, "/") {
			v.add("edge.admin_socket", "must be an absolute path")
		}
	}
}

func integer(x any) (int, bool) {
	switch n := x.(type) {
	case int64:
		i := int(n)
		return i, int64(i) == n
	case int:
		return n, true
	default:
		return 0, false
	}
}
func number(x any) (float64, bool) {
	switch n := x.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func hostname(s string) (string, error) {
	if !utf8.ValidString(s) || !slicesASCII(s) {
		return "", errorsHost()
	}
	s = strings.TrimSuffix(strings.ToLower(s), ".")
	if len(s) == 0 || len(s) > 253 {
		return "", errorsHost()
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errorsHost()
		}
		for _, r := range label {
			if !(r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return "", errorsHost()
			}
		}
	}
	return s, nil
}
func slicesASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}
func errorsHost() error {
	return fmt.Errorf("must be a valid lower-case ASCII hostname without a trailing dot")
}
