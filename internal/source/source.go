// Package source captures the exact Git-backed build context for a Version.
package source

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var (
	// ErrNotGitWorkTree is returned when the requested source is not a Git
	// working tree. Version creation deliberately refuses non-Git sources.
	ErrNotGitWorkTree = errors.New("source is not a git working tree")
	// ErrMissingBuildControl is returned when the root Dockerfile is absent or
	// is not a file that can be captured.
	ErrMissingBuildControl = errors.New("source is missing the root Dockerfile")
	// ErrUnsupportedEntry identifies a working-tree entry Git cannot represent
	// in a source tree.
	ErrUnsupportedEntry = errors.New("source contains an unsupported entry")
	// ErrCapture identifies failures while deriving or writing the source tree.
	ErrCapture = errors.New("source capture failed")
	// ErrContextClosed identifies use of a Context after Close.
	ErrContextClosed = errors.New("source context is closed")
	// ErrInvalidObject identifies an object ID that is not part of the captured
	// tree or is not a valid hexadecimal Git object ID.
	ErrInvalidObject = errors.New("source object is invalid")
	// ErrPack identifies failures producing an object pack.
	ErrPack = errors.New("source pack failed")
	// ErrClose identifies failure removing the capture scratch state.
	ErrClose = errors.New("source scratch cleanup failed")
)

var objectIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Context is one immutable snapshot of a working tree. ObjectIDs includes the
// root tree, all subtree objects and all reachable blobs. The unexported state
// owns the temporary index and the object database from which packs are made.
type Context struct {
	TreeID    string
	ObjectIDs []string

	state *contextState
}

type contextState struct {
	mu         sync.Mutex
	repoRoot   string
	scratchDir string
	indexPath  string
	objectSet  map[string]struct{}
	closed     bool
}

// CaptureContext snapshots repoRoot using a temporary Git index. The user's
// real index is never read or modified.
func CaptureContext(repoRoot string) (Context, error) {
	root, err := workTreeRoot(repoRoot)
	if err != nil {
		return Context{}, err
	}

	dockerignore, err := readDockerIgnore(root)
	if err != nil {
		return Context{}, fmt.Errorf("%w: read .dockerignore: %v", ErrCapture, err)
	}
	if err := requireDockerfile(root); err != nil {
		return Context{}, err
	}

	paths, err := contextPaths(root, dockerignore)
	if err != nil {
		return Context{}, fmt.Errorf("%w: walk working tree: %v", ErrCapture, err)
	}

	scratchDir, err := os.MkdirTemp("", "ship-source-")
	if err != nil {
		return Context{}, fmt.Errorf("%w: create scratch directory: %v", ErrCapture, err)
	}
	cleanup := func() { _ = os.RemoveAll(scratchDir) }
	indexPath := filepath.Join(scratchDir, "index")
	indexEnv := []string{"GIT_INDEX_FILE=" + indexPath}
	if err := runGit(root, indexEnv, "read-tree", "--empty"); err != nil {
		cleanup()
		return Context{}, fmt.Errorf("%w: initialize temporary index: %v", ErrCapture, err)
	}

	for _, path := range paths {
		mode, oid, err := hashEntry(root, path)
		if err != nil {
			cleanup()
			return Context{}, fmt.Errorf("%w: hash %q: %v", ErrCapture, path, err)
		}
		if err := runGit(root, indexEnv, "update-index", "--add", "--cacheinfo", mode+","+oid+","+path); err != nil {
			cleanup()
			return Context{}, fmt.Errorf("%w: add %q to temporary index: %v", ErrCapture, path, err)
		}
	}

	treeID, err := gitOutput(root, indexEnv, "write-tree")
	if err != nil || !objectIDPattern.MatchString(treeID) {
		cleanup()
		if err != nil {
			return Context{}, fmt.Errorf("%w: write tree: %v", ErrCapture, err)
		}
		return Context{}, fmt.Errorf("%w: write-tree returned invalid object ID %q", ErrCapture, treeID)
	}
	objectIDs, err := reachableObjects(root, treeID)
	if err != nil {
		cleanup()
		return Context{}, err
	}
	objectSet := make(map[string]struct{}, len(objectIDs))
	for _, oid := range objectIDs {
		objectSet[oid] = struct{}{}
	}
	return Context{
		TreeID:    treeID,
		ObjectIDs: append([]string(nil), objectIDs...),
		state: &contextState{
			repoRoot: root, scratchDir: scratchDir, indexPath: indexPath,
			objectSet: objectSet,
		},
	}, nil
}

// WritePack returns a pack containing exactly the requested reachable objects.
// When missing is empty, it returns a nil byte slice and nil error. That is
// the explicit no-body signal for callers to skip the upload.
func (c Context) WritePack(missing []string) ([]byte, error) {
	if c.state == nil {
		return nil, ErrContextClosed
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if c.state.closed {
		return nil, ErrContextClosed
	}

	ids := make([]string, 0, len(missing))
	seen := make(map[string]struct{}, len(missing))
	for _, raw := range missing {
		if raw != strings.TrimSpace(raw) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidObject, raw)
		}
		oid := strings.ToLower(raw)
		if !objectIDPattern.MatchString(oid) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidObject, raw)
		}
		if _, ok := c.state.objectSet[oid]; !ok {
			return nil, fmt.Errorf("%w: %q is outside captured tree", ErrInvalidObject, raw)
		}
		if _, ok := seen[oid]; ok {
			continue
		}
		seen[oid] = struct{}{}
		ids = append(ids, oid)
	}
	if len(ids) == 0 {
		return nil, nil
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", "-C", c.state.repoRoot, "pack-objects", "--stdout", "--no-reuse-object", "--no-reuse-delta")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPack, gitDiagnostic(err, stderr.String()))
	}
	if stdout.Len() == 0 {
		return nil, fmt.Errorf("%w: git produced an empty pack for non-empty input", ErrPack)
	}
	return stdout.Bytes(), nil
}

// Close removes the temporary index and scratch directory. It is idempotent.
func (c Context) Close() error {
	if c.state == nil {
		return nil
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if c.state.closed {
		return nil
	}
	c.state.closed = true
	if err := os.RemoveAll(c.state.scratchDir); err != nil {
		return fmt.Errorf("%w: %v", ErrClose, err)
	}
	return nil
}

func workTreeRoot(repoRoot string) (string, error) {
	if repoRoot == "" {
		return "", fmt.Errorf("%w: empty repository path", ErrNotGitWorkTree)
	}
	absolute, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotGitWorkTree, err)
	}
	root, err := gitOutput(absolute, nil, "rev-parse", "--show-toplevel")
	if err != nil || root == "" {
		if err == nil {
			err = errors.New("git returned no work-tree root")
		}
		return "", fmt.Errorf("%w: %v", ErrNotGitWorkTree, err)
	}
	return filepath.Clean(root), nil
}

func requireDockerfile(root string) error {
	info, err := os.Lstat(filepath.Join(root, "Dockerfile"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrMissingBuildControl
		}
		return fmt.Errorf("%w: inspect Dockerfile: %v", ErrCapture, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: Dockerfile is a directory", ErrMissingBuildControl)
	}
	return nil
}

func readDockerIgnore(root string) ([]ignoreRule, error) {
	data, err := os.ReadFile(filepath.Join(root, ".dockerignore"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return parseIgnoreRules(string(data)), nil
}

func contextPaths(root string, rules []ignoreRule) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == ".git" || strings.HasPrefix(rel, ".git/") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if ignoredPath(rel, rules) && rel != "Dockerfile" && rel != ".dockerignore" {
			return nil
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

func hashEntry(root, rel string) (string, string, error) {
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(path)
	if err != nil {
		return "", "", err
	}
	var input io.Reader
	var close func() error
	mode := "100644"
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", "", err
		}
		input = strings.NewReader(target)
		mode = "120000"
	case info.Mode().IsRegular():
		file, err := os.Open(path)
		if err != nil {
			return "", "", err
		}
		input = file
		close = file.Close
		if info.Mode().Perm()&0o111 != 0 {
			mode = "100755"
		}
	default:
		return "", "", fmt.Errorf("%w: %s", ErrUnsupportedEntry, rel)
	}
	if close != nil {
		defer func() { _ = close() }()
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", "-C", root, "hash-object", "-w", "--stdin")
	cmd.Stdin = input
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("%s", gitDiagnostic(err, stderr.String()))
	}
	oid := strings.TrimSpace(stdout.String())
	if !objectIDPattern.MatchString(oid) {
		return "", "", fmt.Errorf("git returned invalid object ID %q", oid)
	}
	return mode, oid, nil
}

func reachableObjects(root, treeID string) ([]string, error) {
	out, err := gitOutput(root, nil, "rev-list", "--objects", treeID)
	if err != nil {
		return nil, fmt.Errorf("%w: enumerate objects: %v", ErrCapture, err)
	}
	seen := make(map[string]struct{})
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		oid := strings.ToLower(fields[0])
		if !objectIDPattern.MatchString(oid) {
			return nil, fmt.Errorf("%w: rev-list returned invalid object ID %q", ErrCapture, fields[0])
		}
		if _, ok := seen[oid]; ok {
			continue
		}
		seen[oid] = struct{}{}
		ids = append(ids, oid)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: rev-list returned no objects", ErrCapture)
	}
	return ids, nil
}

func gitOutput(root string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = commandEnv(env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%v", gitDiagnostic(err, stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func runGit(root string, env []string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = commandEnv(env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return errors.New(gitDiagnostic(err, stderr.String()))
	}
	return nil
}

func commandEnv(extra []string) []string {
	env := os.Environ()
	for _, item := range extra {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		prefix := key + "="
		filtered := make([]string, 0, len(env)+1)
		for _, existing := range env {
			if !strings.HasPrefix(existing, prefix) {
				filtered = append(filtered, existing)
			}
		}
		env = append(filtered, item)
	}
	return env
}

func gitDiagnostic(runErr error, stderr string) string {
	if text := strings.TrimSpace(stderr); text != "" {
		return text
	}
	return runErr.Error()
}

type ignoreRule struct {
	negated bool
	pattern string
	matcher *regexp.Regexp
	base    bool
}

func parseIgnoreRules(data string) []ignoreRule {
	var rules []ignoreRule
	for _, raw := range strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		negated := strings.HasPrefix(line, "!")
		if negated {
			line = strings.TrimSpace(line[1:])
		}
		line = strings.TrimPrefix(line, "./")
		line = strings.Trim(line, "/")
		if line == "" {
			continue
		}
		rules = append(rules, ignoreRule{
			negated: negated,
			pattern: line,
			matcher: globMatcher(line),
			base:    !strings.Contains(line, "/"),
		})
	}
	return rules
}

func ignoredPath(rel string, rules []ignoreRule) bool {
	ignored := false
	for _, rule := range rules {
		if rule.matches(rel) {
			ignored = !rule.negated
		}
	}
	return ignored
}

func (r ignoreRule) matches(rel string) bool {
	parts := strings.Split(rel, "/")
	if r.base {
		// Docker treats the root build-control files specially. A root rule
		// named exactly like one of them does not turn nested files with the
		// same name into build-control files or hide them as a side effect.
		if r.pattern == ".dockerignore" || r.pattern == "Dockerfile" {
			return rel == r.pattern
		}
		for _, part := range parts {
			if r.matcher.MatchString(part) {
				return true
			}
		}
		return false
	}
	for end := len(parts); end > 0; end-- {
		if r.matcher.MatchString(strings.Join(parts[:end], "/")) {
			return true
		}
	}
	return false
}

func globMatcher(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteByte('^')
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString(`(?:.*/)?`)
				} else {
					b.WriteString(`.*`)
				}
			} else {
				b.WriteString(`[^/]*`)
			}
		case '?':
			b.WriteString(`[^/]`)
		default:
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		}
	}
	b.WriteByte('$')
	return regexp.MustCompile(b.String())
}
