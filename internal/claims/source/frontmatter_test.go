// SPDX-License-Identifier: Apache-2.0

package source

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestFrontMatterForms(t *testing.T) { // F1
	doc := "---\r\nid: BACK-1\r\ntitle: \"fix # not a comment\"\r\nname: 'it''s'\r\n" +
		"labels: [a, \"b, c\"]\r\ndependencies:\r\n  - x\r\n  - 'y z'\r\nnone: []\r\nplain: hello world # trailing\r\n---\r\nbody: not parsed\r\n"
	fm, err := ParseFrontMatter([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"id": "BACK-1", "title": "fix # not a comment", "name": "it's", "plain": "hello world"} {
		if got, ok := fm.Scalar(k); !ok || got != want {
			t.Errorf("Scalar(%q) = %q, %v; want %q", k, got, ok, want)
		}
	}
	for k, want := range map[string][]string{"labels": {"a", "b, c"}, "dependencies": {"x", "y z"}, "none": {}} {
		if got, ok := fm.List(k); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("List(%q) = %#v, %v; want %#v", k, got, ok, want)
		}
	}
	if _, ok := fm.List("id"); ok {
		t.Error("a scalar read as a list reports true")
	}
	if _, ok := fm.Scalar("labels"); ok {
		t.Error("a list read as a scalar reports true")
	}
	if fm.Has("body") || !fm.Has("id") {
		t.Error("Has is wrong")
	}
}

func TestFrontMatterRefusals(t *testing.T) { // F2
	big := strings.Repeat("- x\n", 101)
	long := "id: " + strings.Repeat("a", 4093) // 4097 bytes
	cases := map[string]string{
		"no opening":  "id: a\n---\n",
		"no closing":  "---\nid: a\n",
		"far closing": "---\n" + strings.Repeat("# pad pad pad pad pad pad\n", 700) + "---\n",
		"duplicate":   "---\nid: a\nid: b\n---\n",
		"anchor":      "---\nid: &a x\n---\n",
		"alias":       "---\nid: *a\n---\n",
		"tag":         "---\nid: !!str x\n---\n",
		"merge":       "---\n<<: *x\n---\n",
		"block |":     "---\nid: |\n  x\n---\n",
		"block >":     "---\nid: >\n  x\n---\n",
		"tab indent":  "---\nid:\n\t- x\n---\n",
		"long line":   "---\n" + long + "\n---\n",
		"long list":   "---\nid:\n" + big + "---\n",
		"bad utf8":    "---\nid: \xff\n---\n",
		"flow map":    "---\nid: {a: b}\n---\n",
		"empty":       "",
	}
	for name, in := range cases {
		_, err := ParseFrontMatter([]byte(in))
		var fe *FrontMatterError
		if !errors.As(err, &fe) {
			t.Errorf("%s: err = %v, want *FrontMatterError", name, err)
			continue
		}
		if fe.Line < 1 || fe.Rule == "" || strings.Contains(err.Error(), "BACK") || strings.Contains(err.Error(), "\xff") {
			t.Errorf("%s: bad error %q", name, err)
		}
	}
	fm, err := ParseFrontMatter([]byte("---\nid: a\nlabels: &a [x]\n---\n"))
	if err == nil {
		t.Error("anchor in an unread key returned no error")
	}
	if id, ok := fm.Scalar("id"); !ok || id != "a" {
		t.Errorf("Scalar(id) = %q, %v after a refused unread key", id, ok)
	}
	if !fm.refused("labels") || fm.Has("labels") {
		t.Error("labels was not marked refused")
	}
}

func TestFrontMatterHostileInputs(t *testing.T) { // F3
	seeds := []string{
		"---\nlabels: [a, b", "---\nlabels: [a, \"b", "---\nid: 'x", "---\nid: \"x\\", "---\nid: \x00\n---\n",
		"---\n" + strings.Repeat("[", 5000) + "\n---\n", "---\nk:\n" + strings.Repeat("  - ", 50) + "\n---\n",
		"---\n" + strings.Repeat("a", 1<<20), "---\nk: [[[[]]]]\n---\n", "---\n:\n---\n", "---\n: x\n---\n",
		"---\n-\n---\n", "---\nk:\n-\n- \n---\n", "---\nk: [,]\n---\n", "---\nk: [\n---\n", "---", "---\r", "---\n---",
		"---\nk: \"\\u00e9\"\n---\n", "---\n#\n---\n", "---\n\n\n---\n", "---\nk:\n  nested: 1\n---\n",
		"---\nk: >-\n" + strings.Repeat("  x\n\n", 400) + "---\n", "---\nk: |\n" + strings.Repeat(" ", 3000) + "\n---\n",
	}
	// Each loop iteration is counted, not timed. Every loop advances over its
	// input, and a value is read at most a few times (key scan, value scan), so
	// the bound is 4 steps per input byte plus 64.
	for _, s := range seeds {
		st := &steps{}
		_, _ = parseFrontMatter([]byte(s), st)
		if limit := 4*len(s) + 64; st.n > limit {
			t.Errorf("input of %d bytes took %d loop steps, limit %d", len(s), st.n, limit)
		}
	}
}

func FuzzParseFrontMatter(f *testing.F) {
	for _, s := range []string{"---\nid: a\n---\n", "---\nl: [a, \"b\"]\n---\n", "---\nl:\n  - a\n---\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) { _, _ = ParseFrontMatter(in) })
}
