package source

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestCaptureContextMatchesWorkingTreeAndPacks(t *testing.T) {
	repo := sourceFixture(t)

	first, err := CaptureContext(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := first.Close(); err != nil {
			t.Error(err)
		}
	}()

	tree := readTree(t, repo, first.TreeID)
	wantNames := []string{
		".dockerignore", ".gitignore", "Dockerfile", "dirty.txt", "gitignored.txt",
		"link", "nested/.dockerignore", "nested/deep/keep.txt",
		"nested/ignored/keep.txt", "script.sh", "untracked.txt",
	}
	gotNames := make([]string, 0, len(tree))
	for name := range tree {
		gotNames = append(gotNames, name)
	}
	sort.Strings(gotNames)
	if fmt.Sprint(gotNames) != fmt.Sprint(wantNames) {
		t.Fatalf("captured names = %v, want %v", gotNames, wantNames)
	}
	for _, excluded := range []string{".git/config", "dockerignored.txt", "ignored.secret", "nested/deep/drop.txt", "nested/ignored/drop.txt"} {
		if _, ok := tree[excluded]; ok {
			t.Fatalf("excluded path captured: %s", excluded)
		}
	}

	if got := tree["dirty.txt"].content; got != "dirty content\n" {
		t.Fatalf("dirty blob = %q, want dirty content", got)
	}
	if got := tree["script.sh"].mode; got != "100755" {
		t.Fatalf("script mode = %s, want 100755", got)
	}
	if got := tree["link"]; got.mode != "120000" || got.content != "dirty.txt" {
		t.Fatalf("symlink entry = %#v, want mode 120000 target dirty.txt", got)
	}
	if tree["Dockerfile"].content == "" || tree[".dockerignore"].content == "" {
		t.Fatal("mandatory build-control files were not captured")
	}

	repeat, err := CaptureContext(repo)
	if err != nil {
		t.Fatal(err)
	}
	if repeat.TreeID != first.TreeID {
		t.Fatalf("repeat tree = %s, want %s", repeat.TreeID, first.TreeID)
	}
	pack, err := repeat.WritePack(nil)
	if err != nil {
		t.Fatal(err)
	}
	if pack != nil {
		t.Fatalf("pack for no missing objects has %d bytes, want nil signal", len(pack))
	}
	if err := repeat.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := repeat.WritePack(nil); !errors.Is(err, ErrContextClosed) {
		t.Fatalf("WritePack after Close error = %v, want ErrContextClosed", err)
	}

	subset := []string{tree["dirty.txt"].oid, tree["script.sh"].oid}
	pack, err = first.WritePack(subset)
	if err != nil {
		t.Fatal(err)
	}
	if len(pack) == 0 {
		t.Fatal("non-empty missing set produced an empty pack")
	}
	assertPackObjects(t, repo, pack, subset)
}

func TestCaptureContextRefusesNonGitDirectory(t *testing.T) {
	_, err := CaptureContext(t.TempDir())
	if !errors.Is(err, ErrNotGitWorkTree) {
		t.Fatalf("error = %v, want ErrNotGitWorkTree", err)
	}
}

type treeEntry struct {
	mode    string
	oid     string
	content string
}

func readTree(t *testing.T, repo, treeID string) map[string]treeEntry {
	t.Helper()
	out := git(t, repo, "ls-tree", "-r", "--full-tree", treeID)
	entries := make(map[string]treeEntry)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			t.Fatalf("bad ls-tree line %q", line)
		}
		meta := strings.Fields(parts[0])
		if len(meta) != 3 {
			t.Fatalf("bad ls-tree metadata %q", parts[0])
		}
		content := git(t, repo, "cat-file", "-p", meta[2])
		entries[parts[1]] = treeEntry{mode: meta[0], oid: meta[2], content: content}
	}
	return entries
}

func sourceFixture(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "config", "user.email", "source-test@example.invalid")
	git(t, repo, "config", "user.name", "source-test")

	writeFile(t, filepath.Join(repo, ".dockerignore"), "# root rules\n"+
		"dockerignored.txt\n"+
		"Dockerfile\n"+
		".dockerignore\n"+
		"**/*.secret\n"+
		"nested/ignored/*\n"+
		"!nested/ignored/keep.txt\n"+
		"nested/**/drop.txt\n")
	writeFile(t, filepath.Join(repo, ".gitignore"), "gitignored.txt\n")
	writeFile(t, filepath.Join(repo, "Dockerfile"), "FROM scratch\n")
	writeFile(t, filepath.Join(repo, "dirty.txt"), "initial content\n")
	writeFile(t, filepath.Join(repo, "script.sh"), "#!/bin/sh\nprintf script\n")
	if err := os.Chmod(filepath.Join(repo, "script.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "nested", ".dockerignore"), "*.tmp\n")
	writeFile(t, filepath.Join(repo, "nested", "deep", "keep.txt"), "nested keep\n")
	writeFile(t, filepath.Join(repo, "nested", "deep", "drop.txt"), "nested drop\n")
	writeFile(t, filepath.Join(repo, "nested", "ignored", "keep.txt"), "re-included\n")
	writeFile(t, filepath.Join(repo, "nested", "ignored", "drop.txt"), "ignored\n")
	writeFile(t, filepath.Join(repo, "dockerignored.txt"), "must not ship\n")
	writeFile(t, filepath.Join(repo, "ignored.secret"), "must not ship\n")
	writeFile(t, filepath.Join(repo, "gitignored.txt"), "must ship\n")
	writeFile(t, filepath.Join(repo, "untracked.txt"), "untracked\n")
	if err := os.Symlink("dirty.txt", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}

	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "initial")
	writeFile(t, filepath.Join(repo, "dirty.txt"), "dirty content\n")
	return repo
}

func assertPackObjects(t *testing.T, repo string, pack []byte, want []string) {
	t.Helper()
	packPath := filepath.Join(t.TempDir(), "subset.pack")
	if err := os.WriteFile(packPath, pack, 0o600); err != nil {
		t.Fatal(err)
	}
	gitWithStdin(t, repo, packPath, "index-pack", "--stdin", "--fix-thin", "--keep=source-test")
	indexes, err := filepath.Glob(filepath.Join(repo, ".git", "objects", "pack", "*.idx"))
	if err != nil || len(indexes) != 1 {
		t.Fatalf("pack indexes = %v, error = %v", indexes, err)
	}
	output := git(t, repo, "verify-pack", "-v", indexes[0])
	got := make(map[string]bool)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && len(fields[0]) == 40 && strings.HasPrefix(fields[1], "blob") {
			got[fields[0]] = true
		}
	}
	wantSet := make(map[string]bool, len(want))
	for _, oid := range want {
		wantSet[oid] = true
	}
	if fmt.Sprint(got) != fmt.Sprint(wantSet) {
		t.Fatalf("packed objects = %v, want %v; verify-pack output:\n%s", got, wantSet, output)
	}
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
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func gitWithStdin(t *testing.T, dir, input string, args ...string) {
	t.Helper()
	file, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Stdin = bufio.NewReader(file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
