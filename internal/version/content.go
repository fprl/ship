package version

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrSubmodule = errors.New("submodule content")
	ErrLFS       = errors.New("Git LFS content")
)

const maxReportedContentPaths = 10

// ContentRefusalError identifies content in a bound commit that v0 cannot
// deploy. The box returns this before creating an operation, so a direct
// credential invocation cannot bypass the policy.
type ContentRefusalError struct {
	Kind      error
	Cause     string
	Paths     []string
	Remaining int
}

func (e *ContentRefusalError) Error() string {
	var b strings.Builder
	b.WriteString(e.Cause)
	b.WriteString(":\n")
	for _, path := range e.Paths {
		b.WriteString("  ")
		b.WriteString(path)
		b.WriteByte('\n')
	}
	if e.Remaining > 0 {
		fmt.Fprintf(&b, "  and %d more\n", e.Remaining)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (e *ContentRefusalError) Unwrap() error { return e.Kind }

// InspectCommitContent enforces the content policy for the exact commit the
// gateway bound to an upload ref. Attributes are resolved from that commit,
// never from a worktree.
func InspectCommitContent(repo, commit string) error {
	gitlinks, err := gitCommitGitlinks(repo, commit)
	if err != nil {
		return fmt.Errorf("inspect bound commit: %w", err)
	}
	if len(gitlinks) != 0 {
		return contentRefusal(ErrSubmodule, "v0 does not deploy submodule content", gitlinks)
	}

	paths, err := gitCommitPaths(repo, commit)
	if err != nil {
		return fmt.Errorf("inspect bound commit: %w", err)
	}
	if len(paths) == 0 {
		return nil
	}
	input := make([]byte, 0)
	for _, path := range paths {
		input = append(input, path...)
		input = append(input, 0)
	}
	attrs, err := GitRun(context.Background(), repo, nil, bytes.NewReader(input), "check-attr", "--source="+commit, "--stdin", "-z", "filter")
	if err != nil {
		return fmt.Errorf("inspect bound commit attributes: %w", err)
	}
	var lfsPaths []string
	fields := bytes.Split(attrs, []byte{0})
	for i := 0; i+2 < len(fields); i += 3 {
		if string(fields[i+1]) == "filter" && string(fields[i+2]) == "lfs" {
			lfsPaths = append(lfsPaths, string(fields[i]))
		}
	}
	if len(lfsPaths) != 0 {
		return contentRefusal(ErrLFS, "v0 does not resolve LFS pointers", lfsPaths)
	}
	return nil
}

func gitCommitGitlinks(repo, commit string) ([]string, error) {
	output, err := GitRun(context.Background(), repo, nil, nil, "ls-tree", "-r", "-z", commit)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range bytes.Split(output, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		metadata, path, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			return nil, errors.New("git ls-tree returned a malformed entry")
		}
		fields := bytes.Fields(metadata)
		if len(fields) != 3 {
			return nil, errors.New("git ls-tree returned malformed metadata")
		}
		if string(fields[0]) == "160000" {
			paths = append(paths, string(path))
		}
	}
	return paths, nil
}

func gitCommitPaths(repo, commit string) ([]string, error) {
	output, err := GitRun(context.Background(), repo, nil, nil, "ls-tree", "-r", "-z", "--name-only", commit)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, path := range bytes.Split(output, []byte{0}) {
		if len(path) != 0 {
			paths = append(paths, string(path))
		}
	}
	return paths, nil
}

func contentRefusal(kind error, cause string, paths []string) error {
	err := &ContentRefusalError{Kind: kind, Cause: cause}
	for _, path := range paths {
		if len(err.Paths) == maxReportedContentPaths {
			err.Remaining++
			continue
		}
		err.Paths = append(err.Paths, path)
	}
	return err
}
