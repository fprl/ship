package version

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"ship/internal/records"
)

// UploadRefPrefix is the only ref namespace a product key may create. An upload
// ref is transport state: it names pushed source, never product intent.
const UploadRefPrefix = "refs/ship/upload/"

// maxPushInputBytes bounds one push. receive-pack streams to index-pack, so this
// is a policy limit rather than the memory limit the old body cap was.
const maxPushInputBytes = "2147483648"

// EnsureAppRepo returns the App's bare source repository, creating it with the
// durability and policy configuration SPEC §19 requires. core.fsync is the P9
// rule: under git's default, a power cut after an acknowledged push left empty
// object files while the ref survived, so a ref alone was not a durable receipt.
func EnsureAppRepo(root, appID string) (string, error) {
	var repo string
	err := records.WithAppLock(root, appID, func() error {
		var err error
		repo, err = ensureAppRepo(root, appID)
		return err
	})
	return repo, err
}

func ensureAppRepo(root, appID string) (string, error) {
	reposDir := filepath.Join(root, "source", "repos")
	if err := os.MkdirAll(reposDir, 0700); err != nil {
		return "", err
	}
	repo := AppRepo(root, appID)
	if exists, err := existingAppRepo(repo); exists || err != nil {
		if err != nil {
			return "", err
		}
		return repo, nil
	}
	tmp, err := os.MkdirTemp(reposDir, "."+appID+".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0700); err != nil {
		return "", err
	}
	if err := exec.Command("git", "init", "--bare", "--quiet", tmp).Run(); err != nil {
		return "", err
	}
	settings := [][2]string{
		{"core.fsync", "objects,derived-metadata,reference"},
		{"core.fsyncMethod", "fsync"},
		{"receive.fsckObjects", "true"},
		{"receive.denyDeletes", "true"},
		{"receive.denyNonFastForwards", "true"},
		{"receive.maxInputSize", maxPushInputBytes},
	}
	for _, setting := range settings {
		if err := exec.Command("git", "--git-dir="+tmp, "config", setting[0], setting[1]).Run(); err != nil {
			return "", fmt.Errorf("configure %s: %w", setting[0], err)
		}
	}
	hook := filepath.Join(tmp, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexec "+ShipBinaryPath+" _pre-receive\n"), 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0700); err != nil {
		return "", err
	}
	if err := validateAppRepo(tmp); err != nil {
		return "", fmt.Errorf("configure App source repository: %w", err)
	}
	if exists, err := existingAppRepo(repo); exists || err != nil {
		if err != nil {
			return "", err
		}
		return repo, nil
	}
	if err := records.SyncTree(tmp); err != nil {
		return "", fmt.Errorf("durabilize App source repository: %w", err)
	}
	if err := os.Rename(tmp, repo); err != nil {
		// Rename has replace semantics. Treat a target that appeared between
		// the existence check and rename as the winner, then let the deferred
		// cleanup discard this temporary tree.
		if exists, existingErr := existingAppRepo(repo); exists || existingErr != nil {
			if existingErr != nil {
				return "", existingErr
			}
			return repo, nil
		}
		return "", err
	}
	if err := records.SyncDir(reposDir); err != nil {
		return "", fmt.Errorf("durabilize App repository publication: %w", err)
	}
	return repo, nil
}

func existingAppRepo(repo string) (bool, error) {
	info, err := os.Stat(repo)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return true, errors.New("App source repository is not a directory")
	}
	if err := validateAppRepo(repo); err != nil {
		return true, fmt.Errorf("App source repository is not fully configured: %w", err)
	}
	return true, nil
}

func validateAppRepo(repo string) error {
	settings := [][2]string{
		{"core.fsync", "objects,derived-metadata,reference"},
		{"core.fsyncMethod", "fsync"},
		{"receive.fsckObjects", "true"},
		{"receive.denyDeletes", "true"},
		{"receive.denyNonFastForwards", "true"},
		{"receive.maxInputSize", maxPushInputBytes},
	}
	for _, setting := range settings {
		out, err := exec.Command("git", "--git-dir="+repo, "config", "--get", setting[0]).Output()
		if err != nil || strings.TrimSpace(string(out)) != setting[1] {
			return fmt.Errorf("missing %s=%s", setting[0], setting[1])
		}
	}
	hook := filepath.Join(repo, "hooks", "pre-receive")
	data, err := os.ReadFile(hook)
	if err != nil {
		return fmt.Errorf("missing pre-receive hook: %w", err)
	}
	if string(data) != "#!/bin/sh\nexec "+ShipBinaryPath+" _pre-receive\n" {
		return errors.New("pre-receive hook is not Ship's validator")
	}
	info, err := os.Stat(hook)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode().Perm()&0700 != 0700 {
		return errors.New("pre-receive hook is not executable")
	}
	return nil
}

// ShipBinaryPath is the installed box binary the pre-receive shim execs.
var ShipBinaryPath = "/usr/local/bin/ship"

// UploadRefCommit resolves the commit an upload ref points at, or "" when the
// ref does not exist.
func UploadRefCommit(repo, sourceRequest string) string {
	out, err := exec.Command("git", "--git-dir="+repo, "rev-parse", "--verify", "--quiet",
		UploadRefPrefix+sourceRequest+"^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(out)))
}

// DeleteUploadRef drops one upload ref during retention. A ref that is already
// gone is not an error: retention must converge, not insist on history.
func DeleteUploadRef(repo, sourceRequest string) error {
	cmd := exec.Command("git", "--git-dir="+repo, "update-ref", "-d", UploadRefPrefix+sourceRequest)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.ExitStatus() == 1 {
				return nil
			}
		}
		return fmt.Errorf("delete upload ref: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// MaintainAppRepo lets ordinary Git maintenance reclaim what pruned refs
// released. It never uses --prune=now: a concurrent build reads this repository.
func MaintainAppRepo(repo string) error {
	return exec.Command("git", "--git-dir="+repo, "gc", "--auto", "--quiet").Run()
}
