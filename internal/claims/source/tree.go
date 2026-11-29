// SPDX-License-Identifier: Apache-2.0

package source

import (
	"errors"
	"slices"
	"strings"
)

// Tree errors. Text never holds a path from the tree.
var (
	ErrNotFound    = errors.New("source: not found")
	ErrTooLarge    = errors.New("source: file too large")
	ErrBadPath     = errors.New("source: bad path")
	ErrBadHead     = errors.New("source: head is not 40 lower-case hex")
	ErrHeadMissing = errors.New("source: head commit is not in the repository")
)

// Kind is the type of a tree entry.
type Kind int

// The entry kinds. KindFile is a regular blob; symlinks, submodules and
// anything else are KindOther.
const (
	KindFile Kind = iota
	KindDir
	KindOther
)

// Entry is one direct child of a directory. ID is the blob id (GitTree) or the
// path (MapTree); Read takes the whole entry.
type Entry struct {
	Name string
	Kind Kind
	Size int64
	ID   string
}

// Tree is a read-only view of one commit. ReadDir("") is the repository root,
// entries come in byte order of Name, and a missing directory is ErrNotFound.
// Read of an entry over MaxFileBytes is ErrTooLarge and reads nothing.
type Tree interface {
	ReadDir(dir string) ([]Entry, error)
	Read(e Entry) ([]byte, error)
}

// MapTree is a Tree held in memory: path to content, directories derived from
// the paths.
type MapTree map[string]string

// ReadDir implements Tree.
func (m MapTree) ReadDir(dir string) ([]Entry, error) {
	prefix := ""
	if dir != "" {
		prefix = strings.TrimSuffix(dir, "/") + "/"
	}
	seen := map[string]Entry{}
	for p, content := range m {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || rest == "" {
			continue
		}
		name, _, nested := strings.Cut(rest, "/")
		if nested {
			seen[name] = Entry{Name: name, Kind: KindDir}
		} else {
			seen[name] = Entry{Name: name, Kind: KindFile, Size: int64(len(content)), ID: p}
		}
	}
	if len(seen) == 0 && dir != "" {
		return nil, ErrNotFound
	}
	out := make([]Entry, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Read implements Tree.
func (m MapTree) Read(e Entry) ([]byte, error) {
	if e.Size > MaxFileBytes {
		return nil, ErrTooLarge
	}
	content, ok := m[e.ID]
	if !ok || e.Kind != KindFile {
		return nil, ErrNotFound
	}
	return []byte(content), nil
}
