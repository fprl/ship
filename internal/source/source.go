// Package source inspects the local Git work tree Ship deploys from. Ship
// deploys a commit (SPEC §7), so this package resolves and validates HEAD and
// nothing more: there is no snapshot, no temporary index and no .dockerignore
// engine, because Podman applies ignore rules to the checked-out commit on the
// box exactly as it would locally.
package source

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

var (
	ErrNotGitWorkTree = errors.New("not a Git work tree")
	ErrNoCommit       = errors.New("HEAD does not point at a commit")
	ErrShallow        = errors.New("shallow repository")
	ErrObjectFormat   = errors.New("unsupported object format")
	ErrSubmodule      = errors.New("submodule content")
	ErrLFS            = errors.New("Git LFS content")
	ErrInspect        = errors.New("could not inspect repository")
)

// maxReportedPaths bounds the refusal message; a wholly dirty tree must not
// print thousands of lines.
const maxReportedPaths = 10

// Snapshot is the committed source Ship will deploy.
type Snapshot struct {
	Root   string
	Commit string
}

// DirtyError names the paths that make the work tree undeployable. Ship refuses
// rather than warning: a warning that deploys HEAD anyway ships code the human
// is not looking at.
type DirtyError struct {
	Paths     []string
	Remaining int
}

func (e *DirtyError) Error() string {
	var b strings.Builder
	b.WriteString("working tree has uncommitted changes:\n")
	for _, path := range e.Paths {
		b.WriteString("  " + path + "\n")
	}
	if e.Remaining > 0 {
		fmt.Fprintf(&b, "  and %d more\n", e.Remaining)
	}
	b.WriteString("commit them, then deploy")
	return b.String()
}

// Inspect resolves the work tree's HEAD commit, refusing every repository shape
// v0 does not accept. Each refusal states its own cause.
func Inspect(repoRoot string) (Snapshot, error) {
	abs, err := filepath.Abs(repoRoot)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	}
	root, err := gitOutput(abs, "rev-parse", "--show-toplevel")
	if err != nil {
		return Snapshot{}, ErrNotGitWorkTree
	}
	if shallow, err := gitOutput(root, "rev-parse", "--is-shallow-repository"); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	} else if shallow == "true" {
		// Push from a shallow clone is restricted and P9 never proved its
		// behaviour, so the client refuses it here with a clear cause.
		return Snapshot{}, ErrShallow
	}
	format, err := gitOutput(root, "rev-parse", "--show-object-format")
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	}
	if format != "sha1" {
		return Snapshot{}, fmt.Errorf("%w: %s (v0 accepts sha1 only)", ErrObjectFormat, format)
	}
	status, err := gitOutput(root, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		// Git's status machinery may invoke an unavailable LFS filter. Inspect
		// the attributes directly so refusing LFS content never requires git-lfs.
		if paths, lfsErr := gitLFSPaths(root); lfsErr == nil && len(paths) > 0 {
			return Snapshot{}, unsupportedPathsError(ErrLFS,
				"Git LFS content is not supported",
				"v0 does not resolve LFS pointers; the build would contain pointer text", paths)
		}
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	}
	if status != "" {
		return Snapshot{}, dirtyError(status)
	}
	if paths, err := gitSubmodulePaths(root); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	} else if len(paths) > 0 {
		return Snapshot{}, unsupportedPathsError(ErrSubmodule,
			"committed submodules are not supported",
			"v0 does not deploy submodule content; the checkout would be an empty directory", paths)
	}
	if paths, err := gitLFSPaths(root); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	} else if len(paths) > 0 {
		return Snapshot{}, unsupportedPathsError(ErrLFS,
			"Git LFS content is not supported",
			"v0 does not resolve LFS pointers; the build would contain pointer text", paths)
	}
	commit, err := gitOutput(root, "rev-parse", "HEAD")
	if err != nil || len(commit) != 40 {
		return Snapshot{}, ErrNoCommit
	}
	return Snapshot{Root: root, Commit: strings.ToLower(commit)}, nil
}

func gitSubmodulePaths(dir string) ([]string, error) {
	output, err := gitOutputBytes(dir, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range bytes.Split(output, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		metadata, path, ok := bytes.Cut(entry, []byte{'\t'})
		if ok && bytes.HasPrefix(metadata, []byte("160000 ")) {
			paths = append(paths, string(path))
		}
	}
	return paths, nil
}

func gitLFSPaths(dir string) ([]string, error) {
	tracked, err := gitOutputBytes(dir, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	output, err := gitOutputBytesWithInput(dir, tracked, "check-attr", "--stdin", "-z", "filter")
	if err != nil {
		return nil, err
	}
	var paths []string
	fields := bytes.Split(output, []byte{0})
	for i := 0; i+2 < len(fields); i += 3 {
		if string(fields[i+1]) == "filter" && string(fields[i+2]) == "lfs" {
			paths = append(paths, string(fields[i]))
		}
	}
	return paths, nil
}

type unsupportedPathsErr struct {
	sentinel  error
	header    string
	cause     string
	paths     []string
	remaining int
}

func (e *unsupportedPathsErr) Error() string {
	var b strings.Builder
	b.WriteString(e.header + ":\n")
	for _, path := range e.paths {
		b.WriteString("  " + path + "\n")
	}
	if e.remaining > 0 {
		fmt.Fprintf(&b, "  and %d more\n", e.remaining)
	}
	b.WriteString(e.cause)
	return b.String()
}

func (e *unsupportedPathsErr) Unwrap() error { return e.sentinel }

func unsupportedPathsError(sentinel error, header, cause string, paths []string) error {
	err := &unsupportedPathsErr{sentinel: sentinel, header: header, cause: cause}
	for _, path := range paths {
		if len(err.paths) == maxReportedPaths {
			err.remaining++
			continue
		}
		err.paths = append(err.paths, path)
	}
	return err
}

func dirtyError(status string) error {
	err := &DirtyError{}
	for _, line := range strings.Split(status, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(err.Paths) == maxReportedPaths {
			err.Remaining++
			continue
		}
		err.Paths = append(err.Paths, strings.TrimSpace(line))
	}
	return err
}

func gitOutput(dir string, args ...string) (string, error) {
	stdout, err := gitOutputBytes(dir, args...)
	return strings.TrimSpace(string(stdout)), err
}

func gitOutputBytes(dir string, args ...string) ([]byte, error) {
	return gitOutputBytesWithInput(dir, nil, args...)
}

func gitOutputBytesWithInput(dir string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	if err := cmd.Run(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return nil, fmt.Errorf("%w: %s", err, message)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
