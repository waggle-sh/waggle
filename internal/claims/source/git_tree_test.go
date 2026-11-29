// SPDX-License-Identifier: Apache-2.0

package source

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// isolate skips without git and keeps every child away from the user's config.
func isolate(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range scrubbedGitEnv {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "fx", "GIT_AUTHOR_EMAIL": "fx@localhost",
		"GIT_COMMITTER_NAME": "fx", "GIT_COMMITTER_EMAIL": "fx@localhost"} {
		t.Setenv(k, v)
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, rel string, data []byte, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal(err)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	return dir
}

func commitAll(t *testing.T, dir string) string {
	t.Helper()
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", "c")
	return gitRun(t, dir, "rev-parse", "HEAD")
}

func TestGitTreeReadDirAndRead(t *testing.T) { // G1
	isolate(t)
	dir := newRepo(t)
	big := bytes.Repeat([]byte("x"), 70*1024)
	data := []byte("line one\nline two\n\x00\xff")
	writeFile(t, dir, "plain.md", data, 0o644)
	writeFile(t, dir, "run.sh", []byte("#!/bin/sh\n"), 0o755)
	writeFile(t, dir, "big.md", big, 0o644)
	writeFile(t, dir, "sub/inner.md", []byte("inner"), 0o644)
	if err := os.Symlink("plain.md", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("a", 40)+",mod")
	gitRun(t, dir, "commit", "-q", "-m", "c")
	head := gitRun(t, dir, "rev-parse", "HEAD")

	gt, err := OpenGitTree(context.Background(), dir, head)
	if err != nil {
		t.Fatal(err)
	}
	defer gt.Close()
	es, err := gt.ReadDir("")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		kind Kind
		size int64
	}{
		"big.md": {KindFile, int64(len(big))}, "link": {KindOther, int64(len("plain.md"))},
		"mod": {KindOther, 0}, "plain.md": {KindFile, int64(len(data))},
		"run.sh": {KindFile, int64(len("#!/bin/sh\n"))}, "sub": {KindDir, 0},
	}
	if len(es) != len(want) || !slices.IsSortedFunc(es, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("entries %+v", es)
	}
	byName := map[string]Entry{}
	for _, e := range es {
		byName[e.Name] = e
		if w := want[e.Name]; e.Kind != w.kind || e.Size != w.size {
			t.Errorf("%s: kind %d size %d, want %+v", e.Name, e.Kind, e.Size, w)
		}
	}
	for _, name := range []string{"plain.md", "run.sh"} {
		got, err := gt.Read(byName[name])
		if err != nil {
			t.Fatal(err)
		}
		if name == "plain.md" && !bytes.Equal(got, data) {
			t.Errorf("plain.md bytes %q", got)
		}
	}
	// Many reads work on the one open tree, so one long-lived batch process.
	for i := range 300 {
		got, err := gt.Read(byName["plain.md"])
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("read %d: %v %q", i, err, got)
		}
	}
	if _, err := gt.Read(byName["big.md"]); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big read: %v", err)
	}
	if _, err := gt.Read(byName["link"]); !errors.Is(err, ErrNotFound) {
		t.Errorf("symlink read: %v", err)
	}
	// A caller that understates the size still cannot pull a big blob in.
	liar := byName["big.md"]
	liar.Size = 1
	if _, err := gt.Read(liar); !errors.Is(err, ErrTooLarge) {
		t.Errorf("understated size: %v", err)
	}
	if got, err := gt.Read(byName["plain.md"]); err != nil || !bytes.Equal(got, data) {
		t.Errorf("read after stopped batch: %v", err)
	}
	inner, err := gt.ReadDir("sub")
	if err != nil || len(inner) != 1 || inner[0].Name != "inner.md" {
		t.Errorf("sub: %v %v", inner, err)
	}
	if _, err := gt.ReadDir("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing dir: %v", err)
	}
	if gt.Close() != nil || gt.Close() != nil {
		t.Error("Close twice")
	}
}

func TestOpenGitTreeHead(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	writeFile(t, dir, "a", []byte("a"), 0o644)
	head := commitAll(t, dir)
	for _, bad := range []string{"", "main", strings.ToUpper(head), head[:39], head + "0", "-" + head[1:]} {
		if _, err := OpenGitTree(context.Background(), dir, bad); !errors.Is(err, ErrBadHead) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// A fetch attempt would fail loudly against a remote that does not exist.
	gitRun(t, dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "no-such-remote"))
	if _, err := OpenGitTree(context.Background(), dir, strings.Repeat("0", 40)); !errors.Is(err, ErrHeadMissing) {
		t.Errorf("missing: %v", err)
	}
}

func TestScrubbedGitEnvMatchesStore(t *testing.T) {
	// A literal copy of the list in internal/claims/store, which is unexported.
	want := []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH", "GIT_NAMESPACE",
		"GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_REPLACE_REF_BASE",
		"GIT_NO_REPLACE_OBJECTS", "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE"}
	if !slices.Equal(scrubbedGitEnv, want) {
		t.Fatalf("scrub list drifted: %v", scrubbedGitEnv)
	}
}

func TestGitTreeBadPaths(t *testing.T) { // G2
	isolate(t)
	dir := newRepo(t)
	writeFile(t, dir, "a/b.md", []byte("b"), 0o644)
	head := commitAll(t, dir)
	starts := 0
	gitCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		starts++
		return exec.CommandContext(ctx, name, args...)
	}
	t.Cleanup(func() { gitCommand = exec.CommandContext })
	gt, err := OpenGitTree(context.Background(), dir, head)
	if err != nil {
		t.Fatal(err)
	}
	defer gt.Close()
	before := starts
	for _, bad := range []string{"../x", "a/../x", "-x", "a/-x", "a:b", "a\nb", "a//b", "a/", "/abs", ".", strings.Repeat("a", 300), "a\x00b"} {
		if _, err := gt.ReadDir(bad); !errors.Is(err, ErrBadPath) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if starts != before {
		t.Errorf("%d git processes started for bad paths", starts-before)
	}
	if _, err := gt.ReadDir("a"); err != nil || starts != before+1 {
		t.Errorf("good path: %v, starts %d", err, starts-before)
	}
}

func TestBacklogOverGitTreeIgnoresWorkingTree(t *testing.T) { // B7
	isolate(t)
	dir := newRepo(t)
	writeFile(t, dir, "backlog/tasks/a.md", []byte(task("id: A", "status: To Do")), 0o644)
	writeFile(t, dir, "backlog/tasks/b.md", []byte(task("id: B", "status: To Do")), 0o644)
	head := commitAll(t, dir)
	writeFile(t, dir, "backlog/tasks/a.md", []byte(task("id: A", "status: Done")), 0o644)
	if err := os.Remove(filepath.Join(dir, "backlog/tasks/b.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "backlog/tasks/c.md", []byte(task("id: C", "status: To Do")), 0o644)

	gt, err := OpenGitTree(context.Background(), dir, head)
	if err != nil {
		t.Fatal(err)
	}
	defer gt.Close()
	got := keys(readBacklog(t, gt))
	if want := []string{"bl-a", "bl-b"}; !slices.Equal(got, want) {
		t.Errorf("offered %v, want %v", got, want)
	}
}
