// SPDX-License-Identifier: Apache-2.0

package source

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// gitCommand starts every git process of this file. Tests replace it to count
// starts.
var gitCommand = exec.CommandContext

// scrubbedGitEnv holds parent variables that redirect which repository git
// works on (a copy of the claims store's list).
var scrubbedGitEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH",
	"GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM",
	"GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS", "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE",
}

func gitEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(scrubbedGitEnv, func(s string) bool { return strings.EqualFold(key, s) }) {
			out = append(out, kv)
		}
	}
	return append(out, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_NO_REPLACE_OBJECTS=1")
}

// GitTree is a Tree over one commit of a local repository. It never fetches
// and never reads the working tree or the index.
type GitTree struct {
	ctx  context.Context
	dir  string
	head string

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
}

func isHex40(s string) bool {
	return len(s) == 40 && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	})
}

func (t *GitTree) command(args ...string) *exec.Cmd {
	cmd := gitCommand(t.ctx, "git", args...)
	cmd.Dir = t.dir
	cmd.Env = gitEnv()
	return cmd
}

// OpenGitTree opens head, which must be 40 lower-case hex and already present
// in repoDir.
func OpenGitTree(ctx context.Context, repoDir, head string) (*GitTree, error) {
	if !isHex40(head) {
		return nil, ErrBadHead
	}
	t := &GitTree{ctx: ctx, dir: repoDir, head: head}
	if err := t.command("cat-file", "-e", head+"^{commit}").Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrHeadMissing
	}
	return t, nil
}

func goodDir(dir string) bool {
	if dir == "" {
		return true
	}
	if len(dir) > 255 {
		return false
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" || seg == "." || seg == ".." || seg[0] == '-' {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._ -", c) >= 0) {
				return false
			}
		}
	}
	return true
}

// ReadDir implements Tree.
func (t *GitTree) ReadDir(dir string) ([]Entry, error) {
	if !goodDir(dir) {
		return nil, ErrBadPath
	}
	out, err := t.command("ls-tree", "-z", "--long", t.head+":"+dir).Output()
	if err != nil {
		if t.ctx.Err() != nil {
			return nil, t.ctx.Err()
		}
		return nil, ErrNotFound
	}
	var entries []Entry
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, name, ok := strings.Cut(string(rec), "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 {
			return nil, fmt.Errorf("source: unexpected ls-tree line")
		}
		e := Entry{Name: name, Kind: KindOther, ID: f[2]}
		switch {
		case f[1] == "tree":
			e.Kind = KindDir
		case f[1] == "blob" && (f[0] == "100644" || f[0] == "100755"):
			e.Kind = KindFile
		}
		if f[3] != "-" {
			if e.Size, err = strconv.ParseInt(f[3], 10, 64); err != nil {
				return nil, fmt.Errorf("source: unexpected ls-tree size")
			}
		}
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

// Read implements Tree. It asks the batch process for the listed blob id, so
// no path reaches git on stdin.
func (t *GitTree) Read(e Entry) ([]byte, error) {
	if e.Size > MaxFileBytes {
		return nil, ErrTooLarge
	}
	if e.Kind != KindFile || !isHex40(e.ID) {
		return nil, ErrNotFound
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cmd == nil {
		if err := t.startBatch(); err != nil {
			return nil, err
		}
	}
	data, err := t.readBlob(e.ID)
	if err != nil {
		t.stop()
	}
	return data, err
}

func (t *GitTree) startBatch() error {
	cmd := t.command("cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	t.cmd, t.stdin, t.stdout = cmd, in, bufio.NewReader(out)
	return nil
}

func (t *GitTree) readBlob(id string) ([]byte, error) {
	if _, err := io.WriteString(t.stdin, id+"\n"); err != nil {
		return nil, err
	}
	line, err := t.stdout.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(line)
	if len(f) == 2 && f[1] == "missing" {
		return nil, ErrNotFound
	}
	if len(f) != 3 || f[1] != "blob" {
		return nil, fmt.Errorf("source: unexpected cat-file reply")
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("source: unexpected cat-file size")
	}
	if size > MaxFileBytes {
		return nil, ErrTooLarge // the caller stops the process rather than drain it
	}
	buf := make([]byte, size+1)
	if _, err := io.ReadFull(t.stdout, buf); err != nil {
		return nil, err
	}
	return buf[:size], nil
}

func (t *GitTree) stop() {
	if t.cmd == nil {
		return
	}
	_ = t.stdin.Close()
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
	_ = t.cmd.Wait()
	t.cmd, t.stdin, t.stdout = nil, nil, nil
}

// Close stops the batch process. It is safe to call twice.
func (t *GitTree) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stop()
	return nil
}
