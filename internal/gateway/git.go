package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"ship/internal/records"
	"ship/internal/version"
)

// receivePackRE matches the only Git verb the forced command serves. Git quotes
// the repository argument, which here is an App name, never a path.
var receivePackRE = regexp.MustCompile(`^git-receive-pack '([A-Za-z0-9][A-Za-z0-9_-]{0,62})'$`)

const zeroOID = "0000000000000000000000000000000000000000"

// RunForcedCommand dispatches one product-key session. SSH_ORIGINAL_COMMAND is
// the client's request, so it is data: only the closed allowlist below runs, and
// authorization happens before any pack byte is read. git-upload-pack is
// deliberately absent — serving it would grant every credential read access to
// every deployed commit.
func RunForcedCommand(identityID string, stdin io.Reader, stdout, stderr io.Writer) error {
	original := strings.TrimSpace(os.Getenv("SSH_ORIGINAL_COMMAND"))
	if original == "" {
		return Run(identityID, stdin, stdout)
	}
	match := receivePackRE.FindStringSubmatch(original)
	if match == nil {
		fmt.Fprintln(stderr, "ship: only git-receive-pack and the gateway protocol are permitted")
		return errUnsupportedVerb
	}
	return runReceivePack(identityID, match[1], stdin, stdout, stderr)
}

var errUnsupportedVerb = errors.New("unsupported forced command")

// IsUnsupportedVerb reports whether the CLI should exit non-zero without
// printing a second diagnostic.
func IsUnsupportedVerb(err error) bool { return errors.Is(err, errUnsupportedVerb) }

func runReceivePack(identityID, app string, stdin io.Reader, stdout, stderr io.Writer) error {
	root := storageRoot()
	// Authorization precedes the pack: the identity must be a known owner and
	// the App must exist before receive-pack ever starts reading.
	member, err := records.LoadMember(root, identityID)
	if err != nil || member.Role != "owner" {
		fmt.Fprintln(stderr, "ship: identity is not authorized")
		return errUnsupportedVerb
	}
	appID := records.AppID(app)
	if appID == "" {
		fmt.Fprintln(stderr, "ship: invalid App name")
		return errUnsupportedVerb
	}
	if _, err := records.LoadApp(root, app); err != nil {
		fmt.Fprintln(stderr, "ship: App not found")
		return errUnsupportedVerb
	}
	repo, err := version.EnsureAppRepo(root, appID)
	if err != nil {
		fmt.Fprintln(stderr, "ship: could not open App source repository")
		return errUnsupportedVerb
	}
	cmd := exec.Command("git", "receive-pack", repo)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

// RunPreReceive enforces ref policy while the pushed objects are still
// quarantined, so a refusal leaves nothing on disk. Exactly one creation of
// refs/ship/upload/<request-id> is allowed per push: an upload ref is immutable
// in the mechanism, not by convention, because authorizing a repository is not
// authorizing a ref update.
func RunPreReceive(stdin io.Reader, stderr io.Writer) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 0, 8192), 1<<16)
	updates := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		updates++
		if updates > 1 {
			return denyPush(stderr, "one push may create only one upload ref")
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return denyPush(stderr, "malformed ref update")
		}
		oldOID, newOID, ref := fields[0], fields[1], fields[2]
		id, ok := strings.CutPrefix(ref, version.UploadRefPrefix)
		if !ok {
			return denyPush(stderr, "only "+version.UploadRefPrefix+"<request-id> may be pushed, not "+ref)
		}
		if !records.SourceRequestPattern.MatchString(id) {
			return denyPush(stderr, "malformed upload request ID "+id)
		}
		if newOID == zeroOID {
			return denyPush(stderr, "upload refs cannot be deleted")
		}
		if oldOID != zeroOID {
			return denyPush(stderr, "upload refs are immutable; "+ref+" already exists")
		}
	}
	if err := scanner.Err(); err != nil {
		return denyPush(stderr, "could not read ref updates")
	}
	if updates == 0 {
		return denyPush(stderr, "push contained no ref update")
	}
	return nil
}

func denyPush(stderr io.Writer, message string) error {
	fmt.Fprintln(stderr, "ship: "+message)
	return errRefPolicy
}

var errRefPolicy = errors.New("ref policy violation")

// IsRefPolicyViolation lets the CLI exit non-zero quietly; git already relays
// the hook's stderr to the client.
func IsRefPolicyViolation(err error) bool { return errors.Is(err, errRefPolicy) }
