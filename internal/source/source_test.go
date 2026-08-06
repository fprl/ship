package source

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectCleanHEAD(t *testing.T) {
	repo := committedRepo(t, "tracked.txt")
	snapshot, err := Inspect(repo)
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Root != wantRoot {
		t.Fatalf("root = %q, want %q", snapshot.Root, wantRoot)
	}
	if len(snapshot.Commit) != 40 || snapshot.Commit != strings.ToLower(snapshot.Commit) {
		t.Fatalf("commit = %q, want lowercase 40-hex", snapshot.Commit)
	}
	for _, r := range snapshot.Commit {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("commit = %q, contains non-hex character %q", snapshot.Commit, r)
		}
	}
}

func TestInspectRefusesDirtyTrackedChange(t *testing.T) {
	repo := committedRepo(t, "tracked.txt")
	writeFile(t, filepath.Join(repo, "tracked.txt"), "changed\n")
	var dirty *DirtyError
	_, err := Inspect(repo)
	if !errors.As(err, &dirty) || !containsPath(dirty.Paths, "tracked.txt") {
		t.Fatalf("error = %T %v, want DirtyError naming tracked.txt", err, err)
	}
}

func TestInspectRefusesUntrackedFile(t *testing.T) {
	repo := committedRepo(t, "tracked.txt")
	writeFile(t, filepath.Join(repo, "untracked.txt"), "untracked\n")
	var dirty *DirtyError
	_, err := Inspect(repo)
	if !errors.As(err, &dirty) || !containsPath(dirty.Paths, "untracked.txt") {
		t.Fatalf("error = %T %v, want DirtyError naming untracked.txt", err, err)
	}
}

func TestInspectTruncatesDirtyPaths(t *testing.T) {
	repo := committedRepo(t, "tracked.txt")
	for i := 0; i < maxReportedPaths+3; i++ {
		writeFile(t, filepath.Join(repo, "dirty-"+string(rune('a'+i))+".txt"), "dirty\n")
	}
	var dirty *DirtyError
	_, err := Inspect(repo)
	if !errors.As(err, &dirty) {
		t.Fatalf("error = %T %v, want DirtyError", err, err)
	}
	if len(dirty.Paths) != maxReportedPaths || dirty.Remaining == 0 {
		t.Fatalf("dirty error = %#v, want %d paths and Remaining > 0", dirty, maxReportedPaths)
	}
}

func TestInspectRefusesNonGitDirectory(t *testing.T) {
	_, err := Inspect(t.TempDir())
	if !errors.Is(err, ErrNotGitWorkTree) {
		t.Fatalf("error = %v, want ErrNotGitWorkTree", err)
	}
}

func TestInspectRefusesShallowClone(t *testing.T) {
	full := committedRepo(t, "tracked.txt")
	parent := t.TempDir()
	clone := filepath.Join(parent, "clone")
	git(t, parent, "clone", "--depth", "1", "file://"+full, clone)
	if _, err := os.Stat(clone); err != nil {
		t.Fatal(err)
	}
	_, err := Inspect(clone)
	if !errors.Is(err, ErrShallow) {
		t.Fatalf("error = %v, want ErrShallow", err)
	}
}

func TestInspectRefusesSHA256Repository(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "--object-format=sha256", "-q")
	configureUser(t, repo)
	writeFile(t, filepath.Join(repo, "tracked.txt"), "content\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "initial")
	_, err := Inspect(repo)
	if !errors.Is(err, ErrObjectFormat) {
		t.Fatalf("error = %v, want ErrObjectFormat", err)
	}
}

func TestInspectRefusesRepositoryWithNoCommits(t *testing.T) {
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	_, err := Inspect(repo)
	if !errors.Is(err, ErrNoCommit) {
		t.Fatalf("error = %v, want ErrNoCommit", err)
	}
}

func committedRepo(t *testing.T, name string) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	configureUser(t, repo)
	writeFile(t, filepath.Join(repo, name), "content\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "initial")
	return repo
}

func configureUser(t *testing.T, repo string) {
	t.Helper()
	git(t, repo, "config", "user.email", "source-test@example.invalid")
	git(t, repo, "config", "user.name", "source-test")
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if strings.HasSuffix(path, want) {
			return true
		}
	}
	return false
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
