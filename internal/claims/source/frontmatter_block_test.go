// SPDX-License-Identifier: Apache-2.0

package source

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// backlogFoldedTitle is a task file Backlog.md 1.57.4 wrote itself (backlog
// task create with a long title): it folds the title as "title: >-" over two
// indented lines. Before T-162 the parser read the second line as a stray
// indent and threw the whole file away.
const backlogFoldedTitle = "testdata/backlog-1.57.4-folded-title.md"

func TestFrontMatterBacklogFoldedTitle(t *testing.T) { // T-162
	data, err := os.ReadFile(backlogFoldedTitle)
	if err != nil {
		t.Fatal(err)
	}
	fm, err := ParseFrontMatter(data)
	if !fm.usable() {
		t.Fatalf("file unusable: %v", err)
	}
	var fe *FrontMatterError
	if !errors.As(err, &fe) || fe.Rule != "block-scalar" || fe.Line != 3 {
		t.Fatalf("err = %v, want block-scalar on line 3", err)
	}
	if !fm.refused("title") {
		t.Error("the folded title was not refused")
	}
	for k, want := range map[string]string{"id": "TASK-1", "status": "To Do", "priority": "low", "ordinal": "1000"} {
		if got, ok := fm.Scalar(k); !ok || got != want {
			t.Errorf("Scalar(%s) = %q, %v, want %q", k, got, ok, want)
		}
	}
	if l, ok := fm.List("labels"); !ok || strings.Join(l, ",") != "size-s,chore" {
		t.Errorf("labels = %v, %v", l, ok)
	}
	if l, ok := fm.List("dependencies"); !ok || len(l) != 0 {
		t.Errorf("dependencies = %v, %v", l, ok)
	}
}

func TestFrontMatterBlockScalarForms(t *testing.T) { // T-162
	cases := map[string]string{
		"folded":          "---\ntitle: >\n  a\n  b\nid: X\n---\n",
		"folded strip":    "---\ntitle: >-\n  a\nid: X\n---\n",
		"folded keep":     "---\ntitle: >+\n  a\n\nid: X\n---\n",
		"literal":         "---\ntitle: |\n  a\n\n  b\nid: X\n---\n",
		"literal strip":   "---\ntitle: |-\n    deep\n  shallow\nid: X\n---\n",
		"indent marker":   "---\ntitle: |2\n   a\nid: X\n---\n",
		"comment after":   "---\ntitle: >- # note\n  a\n# top comment\nid: X\n---\n",
		"blank in block":  "---\ntitle: >-\n  a\n   \n  b\nid: X\n---\n",
		"last key":        "---\nid: X\ntitle: >-\n  a\n  b\n---\n",
		"empty block":     "---\ntitle: >-\nid: X\n---\n",
		"block then list": "---\ntitle: |\n  a\nlabels:\n  - x\nid: X\n---\n",
	}
	for name, in := range cases {
		fm, err := ParseFrontMatter([]byte(in))
		if !fm.usable() {
			t.Errorf("%s: unusable: %v", name, err)
			continue
		}
		var fe *FrontMatterError
		if !errors.As(err, &fe) || fe.Rule != "block-scalar" {
			t.Errorf("%s: err = %v, want block-scalar", name, err)
		}
		if id, ok := fm.Scalar("id"); !ok || id != "X" {
			t.Errorf("%s: Scalar(id) = %q, %v", name, id, ok)
		}
		if !fm.refused("title") {
			t.Errorf("%s: title not refused", name)
		}
	}
	// The block ends at the first line in column 0, so a stray indented line
	// after a plain key is still a structural error.
	if fm, err := ParseFrontMatter([]byte("---\nid: X\n  stray\n---\n")); fm.usable() || err == nil {
		t.Error("an indented line under a plain scalar was accepted")
	}
	// A block-scalar id still refuses the id, so the backlog source skips it.
	fm, _ := ParseFrontMatter([]byte("---\nid: >-\n  X\nstatus: To Do\n---\n"))
	if !fm.usable() || !fm.refused("id") {
		t.Error("a block-scalar id was not refused")
	}
}

func TestBacklogOffersFoldedTitleTask(t *testing.T) { // T-162
	data, err := os.ReadFile(backlogFoldedTitle)
	if err != nil {
		t.Fatal(err)
	}
	r := readBacklog(t, MapTree{
		"backlog/tasks/task-1 - long.md":  string(data),
		"backlog/tasks/task-2 - short.md": task("id: TASK-2", "title: Short title", "status: To Do"),
	})
	if got := strings.Join(keys(r), ","); got != "bl-task-1,bl-task-2" {
		t.Errorf("keys = %q, want both tasks; skips %+v", got, r.Skipped)
	}
	for _, s := range r.Skipped {
		t.Errorf("unexpected skip %+v", s)
	}
}
