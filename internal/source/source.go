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

// Inspect resolves the work tree's HEAD commit and validates only local facts
// the box cannot see: dirtiness, shallow history and object format. Content
// policy for the bound commit is enforced by the box.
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
		return Snapshot{}, fmt.Errorf("%w: %v", ErrInspect, err)
	}
	if status != "" {
		return Snapshot{}, dirtyError(status)
	}
	commit, err := gitOutput(root, "rev-parse", "HEAD")
	if err != nil || len(commit) != 40 {
		return Snapshot{}, ErrNoCommit
	}
	return Snapshot{Root: root, Commit: strings.ToLower(commit)}, nil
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
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return "", fmt.Errorf("%w: %s", err, message)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
