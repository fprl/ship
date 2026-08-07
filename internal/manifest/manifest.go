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

type Healthcheck struct {
	HTTP    string
	Command *Command
}

type Process struct {
	Name        string
	Command     Command
	Port        *int
	Limits      *Limits
	Healthcheck *Healthcheck
	Preview     bool
	previewSet  bool
}

type Route struct {
	Name    string
	Host    string
	Path    string
	Process string
}

// Manifest is the resolved slice surface. Routes are expanded to one host and
// path pair each. When a named route expands to more than one pair, its output
// names are <name>-1, <name>-2, ... in lexicographic host/path order. The
// suffix is deliberately derived from sorted content, so equivalent TOML list
// orderings resolve identically. A route with one pair keeps its declared name.
type Manifest struct {
	App       string
	Box       string
	Processes []Process
	Routes    []Route
	Vars      map[string]string
	Bindings  map[string]string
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
	Code    FieldErrorCode
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

type FieldErrorCode string

const (
	FieldErrorUnknownKey  FieldErrorCode = "unknown-key"
	FieldErrorInvalidName FieldErrorCode = "invalid-name"
	FieldErrorCollision   FieldErrorCode = "collision"
)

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
		if strings.Contains(err.Error(), "already exists") {
			return Manifest{}, fmt.Errorf("invalid TOML: duplicate semantic name: %w", err)
		}
		return Manifest{}, fmt.Errorf("invalid TOML: %w", err)
	}
	v := validator{}
	known := map[string]bool{"app": true, "box": true, "processes": true, "vars": true, "webhook": true, "version_urls": true, "routes": true, "bindings": true}
	checkTop(raw, known, &v)
	m := Manifest{Vars: map[string]string{}, Bindings: map[string]string{}}
	m.App = stringValue(raw["app"], "app", &v)
	if m.App == "" {
		v.add("app", "is required")
	} else if !slugRE.MatchString(m.App) {
		v.add("app", "must be a lowercase slug")
	}
	m.Box = stringValue(raw["box"], "box", &v)
	if m.Box == "" {
		v.add("box", "is required and must be non-empty")
	} else if box, err := hostname(m.Box); err != nil {
		v.add("box", err.Error())
	} else {
		m.Box = box
	}
	if _, ok := raw["processes"]; ok {
		m.Processes = parseProcesses(raw["processes"], &v)
	} else {
		m.Processes = []Process{{Name: "web", Command: Command{Kind: CommandImageDefault}}}
	}
	processNames := make(map[string]bool, len(m.Processes))
	for _, p := range m.Processes {
		processNames[p.Name] = true
	}
	if _, ok := raw["routes"]; ok {
		m.Routes = parseRoutes(raw["routes"], processNames, &v)
	} else {
		if processNames["web"] {
			m.Routes = []Route{{Name: "web", Host: m.App + "." + m.Box, Path: "/", Process: "web"}}
		} else {
			v.add("routes", "default route requires a web process")
		}
	}
	routed := make(map[string]bool, len(m.Routes))
	routeNames := make(map[string]bool, len(m.Routes))
	resolvedRoutes := make(map[routePair]string, len(m.Routes))
	for _, route := range m.Routes {
		routed[route.Process] = true
		if routeNames[route.Name] {
			v.add("routes."+route.Name, "duplicate route name")
		}
		routeNames[route.Name] = true
		pair := routePair{host: route.Host, path: route.Path}
		if previous, ok := resolvedRoutes[pair]; ok {
			v.add("routes."+route.Name, fmt.Sprintf("conflicts with route %s: host %q and path %q are indistinguishable", previous, route.Host, route.Path))
		} else {
			resolvedRoutes[pair] = route.Name
		}
	}
	for i := range m.Processes {
		if !m.Processes[i].previewSet {
			m.Processes[i].Preview = routed[m.Processes[i].Name]
		}
		if m.Processes[i].Healthcheck != nil && m.Processes[i].Healthcheck.HTTP != "" && m.Processes[i].Port == nil && !routed[m.Processes[i].Name] {
			v.add("processes."+m.Processes[i].Name+".healthcheck.http", "requires a routed process or a declared port")
		}
	}
	if vars, ok := raw["vars"]; ok {
		parseVars(vars, m.Vars, &v)
	}
	if bindings, ok := raw["bindings"]; ok {
		parseBindings(bindings, m.Bindings, m.Vars, &v)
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

func (v *validator) add(field, msg string) {
	v.errors = append(v.errors, FieldError{Field: field, Message: msg})
}
func (v *validator) addCode(field, msg string, code FieldErrorCode) {
	v.errors = append(v.errors, FieldError{Field: field, Message: msg, Code: code})
}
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
			v.addCode(k, "unknown field", FieldErrorUnknownKey)
		}
	}
	for _, k := range []string{"webhook", "version_urls", "backup"} {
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
			v.addCode("retention."+k, "unknown field", FieldErrorUnknownKey)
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
	if len(m) == 0 {
		v.add("processes", "must contain at least one process entry")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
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
		v.addCode("processes."+name, "process name must be a lowercase slug", FieldErrorInvalidName)
	}
	entry, ok := x.(map[string]any)
	if !ok {
		v.add("processes."+name, "must be a table")
		return
	}
	base := "processes." + name
	for k := range entry {
		if k != "command" && k != "port" && k != "limits" && k != "healthcheck" && k != "preview" {
			v.addCode(base+"."+k, "unknown field", FieldErrorUnknownKey)
		}
	}
	if _, ok := entry["preview"]; ok {
		p.previewSet = true
		preview, ok := entry["preview"].(bool)
		if !ok {
			v.add(base+".preview", "must be a boolean")
		} else {
			p.Preview = preview
		}
	}
	if x, ok := entry["command"]; ok {
		if command, ok := parseCommand(x, base+".command", v); ok {
			p.Command = *command
		}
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

func parseCommand(x any, field string, v *validator) (*Command, bool) {
	switch c := x.(type) {
	case string:
		if c == "" {
			v.add(field, "must not be empty")
			return nil, false
		}
		return &Command{Kind: CommandShell, Shell: c}, true
	case []any:
		if len(c) == 0 {
			v.add(field, "exec command must not be empty")
			return nil, false
		}
		args := make([]string, len(c))
		for i, a := range c {
			var ok bool
			args[i], ok = a.(string)
			if !ok {
				v.add(field, "exec command must contain only strings")
				return nil, false
			}
		}
		return &Command{Kind: CommandExec, Args: args}, true
	default:
		v.add(field, "must be a string or string array")
		return nil, false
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
			v.addCode(field+"."+k, "unknown field", FieldErrorUnknownKey)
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
			v.addCode(field+"."+k, "unknown field", FieldErrorUnknownKey)
		}
	}
	_, hasHTTP := m["http"]
	_, hasCommand := m["command"]
	if hasHTTP && hasCommand {
		v.add(field, "http and command are mutually exclusive")
	}
	if x, ok := m["http"]; ok {
		h.HTTP = stringValue(x, field+".http", v)
		if h.HTTP != "" && (!strings.HasPrefix(h.HTTP, "/") || !utf8.ValidString(h.HTTP)) {
			v.add(field+".http", "must be an absolute path beginning with /")
		}
	}
	if x, ok := m["command"]; ok {
		command, ok := parseCommand(x, field+".command", v)
		if ok {
			h.Command = command
		}
	}
	return h
}

// parseRoutes validates route hosts only as hostname syntax. Grant enforcement
// is a box-side decision because the parser is pure and does not know the
// configured box domain.
func parseRoutes(x any, processNames map[string]bool, v *validator) []Route {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("routes", "must be a table")
		return nil
	}
	keys := make([]string, 0, len(m))
	for name := range m {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	routes := make([]Route, 0, len(keys))
	for _, name := range keys {
		if !slugRE.MatchString(name) {
			v.addCode("routes."+name, "route name must be a lowercase slug", FieldErrorInvalidName)
		}
		entry, ok := m[name].(map[string]any)
		if !ok {
			v.add("routes."+name, "must be a table")
			continue
		}
		base := "routes." + name
		for field := range entry {
			if field != "process" && field != "hosts" && field != "paths" {
				v.addCode(base+"."+field, "unknown field", FieldErrorUnknownKey)
			}
		}
		process := stringValue(entry["process"], base+".process", v)
		if process == "" {
			v.add(base+".process", "is required")
		} else if !processNames[process] {
			v.add(base+".process", "process does not exist")
		}
		hosts := parseStringList(entry["hosts"], base+".hosts", v)
		paths := parseStringList(entry["paths"], base+".paths", v)
		validHosts := make([]string, 0, len(hosts))
		for i, host := range hosts {
			field := fmt.Sprintf("%s.hosts[%d]", base, i)
			normalized, err := hostname(host)
			if err != nil {
				v.add(field, "must be a valid hostname")
				continue
			}
			validHosts = append(validHosts, normalized)
		}
		validPaths := make([]string, 0, len(paths))
		for i, path := range paths {
			field := fmt.Sprintf("%s.paths[%d]", base, i)
			if path == "" || !utf8.ValidString(path) || !strings.HasPrefix(path, "/") {
				v.add(field, "must be a non-empty path prefix beginning with /")
				continue
			}
			validPaths = append(validPaths, path)
		}
		if len(validHosts) == 0 || len(validPaths) == 0 {
			continue
		}
		pairs := make([]routePair, 0, len(validHosts)*len(validPaths))
		for _, host := range validHosts {
			for _, path := range validPaths {
				pairs = append(pairs, routePair{host: host, path: path})
			}
		}
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].host != pairs[j].host {
				return pairs[i].host < pairs[j].host
			}
			return pairs[i].path < pairs[j].path
		})
		for i, pair := range pairs {
			routeName := name
			if len(pairs) > 1 {
				routeName = fmt.Sprintf("%s-%d", name, i+1)
			}
			routes = append(routes, Route{Name: routeName, Host: pair.host, Path: pair.path, Process: process})
		}
	}
	return routes
}

type routePair struct {
	host string
	path string
}

func parseStringList(x any, field string, v *validator) []string {
	values, ok := x.([]any)
	if !ok {
		if x == nil {
			v.add(field, "is required and must be a list of strings")
		} else {
			v.add(field, "must be a list of strings")
		}
		return nil
	}
	if len(values) == 0 {
		v.add(field, "must not be empty")
	}
	result := make([]string, len(values))
	for i, value := range values {
		if s, ok := value.(string); ok {
			result[i] = s
		} else {
			v.add(fmt.Sprintf("%s[%d]", field, i), "must be a string")
		}
	}
	return result
}

func parseVars(x any, out map[string]string, v *validator) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("vars", "must be a table")
		return
	}
	for k, x := range m {
		if !varRE.MatchString(k) {
			v.addCode("vars."+k, "invalid environment name", FieldErrorInvalidName)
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

func parseBindings(x any, out, vars map[string]string, v *validator) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add("bindings", "must be a table")
		return
	}
	for k, x := range m {
		if !varRE.MatchString(k) {
			v.addCode("bindings."+k, "invalid environment name", FieldErrorInvalidName)
		}
		if entry, ok := x.(map[string]any); ok {
			for field := range entry {
				v.addCode("bindings."+k+"."+field, "unknown field", FieldErrorUnknownKey)
			}
		}
		resource := stringValue(x, "bindings."+k, v)
		if _, exists := out[k]; exists {
			v.add("bindings."+k, "duplicate binding")
		}
		if _, exists := vars[k]; exists {
			v.addCode("bindings."+k, "collides with a variable of the same name", FieldErrorCollision)
		}
		out[k] = resource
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
			v.addCode("edge."+k, "unknown field", FieldErrorUnknownKey)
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
