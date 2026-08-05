package client

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"ship/internal/source"
)

// PushError reports a failed source push. The remote's own refusal text is
// preserved: the box's ref-policy validator explains itself, and hiding that
// would leave the human guessing.
type PushError struct {
	Remote string
	Cause  error
}

func (e *PushError) Error() string {
	if e.Remote != "" {
		return "source push rejected: " + e.Remote
	}
	return "source push failed: " + e.Cause.Error()
}

func (e *PushError) Unwrap() error { return e.Cause }

// PushCommit sends HEAD to the App's box-side repository as one immutable
// upload ref. Repeating it with the same commit and request ID is a no-op, so
// a retry after an interrupted deploy is safe.
func PushCommit(ctx context.Context, cfg Config, app string, snapshot source.Snapshot, sourceRequest string) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	refspec := fmt.Sprintf("%s:refs/ship/upload/%s", snapshot.Commit, sourceRequest)
	cmd := exec.CommandContext(ctx, "git", "-C", snapshot.Root,
		"-c", "core.sshCommand="+sshCommandLine(cfg),
		"push", "--quiet", cfg.Target+":"+app, refspec)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return &PushError{Remote: remoteRefusal(stderr.String()), Cause: err}
	}
	return nil
}

// sshCommandLine pins the push to the same host key, identity and strict
// options the envelope transport uses. Git invokes it as a shell word list.
func sshCommandLine(cfg Config) string {
	parts := []string{
		SSHCommandPath, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + shellQuote(cfg.KnownHosts),
		"-i", shellQuote(cfg.Identity),
	}
	return strings.Join(parts, " ")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// remoteRefusal extracts the box's explanation, which git prefixes "remote:".
func remoteRefusal(stderr string) string {
	messages := make([]string, 0, 2)
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "remote:"); ok {
			if text := strings.TrimSpace(rest); text != "" {
				messages = append(messages, text)
			}
		}
	}
	if len(messages) == 0 {
		return ""
	}
	return strings.Join(messages, "; ")
}
