// SPDX-License-Identifier: Apache-2.0

package source

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// FrontMatterError names a line and a rule, never the value.
type FrontMatterError struct {
	Line int
	Rule string
}

func (e *FrontMatterError) Error() string {
	return fmt.Sprintf("front matter line %d: %s", e.Line, e.Rule)
}

type fmValue struct {
	scalar string
	list   []string
	isList bool
	rule   string // non-empty when the value was refused
}

// FrontMatter holds the top-level keys of one file's front matter.
type FrontMatter struct{ m map[string]fmValue }

// Scalar returns the scalar value of key. A list, a missing key and a refused
// value report false.
func (f FrontMatter) Scalar(key string) (string, bool) {
	v, ok := f.m[key]
	if !ok || v.isList || v.rule != "" {
		return "", false
	}
	return v.scalar, true
}

// List returns the list value of key. A scalar, a missing key and a refused
// value report false.
func (f FrontMatter) List(key string) ([]string, bool) {
	v, ok := f.m[key]
	if !ok || !v.isList || v.rule != "" {
		return nil, false
	}
	return v.list, true
}

// Has reports whether key is present with a value that was not refused.
func (f FrontMatter) Has(key string) bool {
	v, ok := f.m[key]
	return ok && v.rule == ""
}

// usable is false for the zero value that a structural error returns.
func (f FrontMatter) usable() bool { return f.m != nil }

// refused reports whether key is present but its value was refused.
func (f FrontMatter) refused(key string) bool { return f.m[key].rule != "" }

// steps counts parser loop iterations so a test can bound them. A nil counter
// counts nothing; it is passed down the parser, never shared.
type steps struct{ n int }

func (s *steps) tick() {
	if s != nil {
		s.n++
	}
}

func fmErr(line int, rule string) (FrontMatter, error) {
	return FrontMatter{}, &FrontMatterError{Line: line, Rule: rule}
}

// ParseFrontMatter reads the YAML subset Backlog.md writes: scalars, inline
// lists and block lists under top-level keys. A structural problem (no opening
// or closing "---", a duplicate key, a tab indent, a merge key, a long line,
// invalid UTF-8) returns a zero FrontMatter and an error. A refused value
// (anchor, alias, tag, block scalar, flow map, nesting, an over-long list)
// returns the other keys, with those values refused, and the first such error.
// A block scalar's indented lines are skipped with it (T-162).
func ParseFrontMatter(data []byte) (FrontMatter, error) { return parseFrontMatter(data, nil) }

// parseFrontMatter is ParseFrontMatter with an optional loop step counter.
func parseFrontMatter(data []byte, st *steps) (FrontMatter, error) {
	lines, rule, at := splitFrontMatter(data, st)
	if rule != "" {
		return fmErr(at, rule)
	}
	m := map[string]fmValue{}
	var first *FrontMatterError
	refuse := func(line int, rule string) string {
		if first == nil {
			first = &FrontMatterError{Line: line, Rule: rule}
		}
		return rule
	}
	for i := 0; i < len(lines); i++ {
		st.tick()
		ln := lines[i]
		no := i + 2
		if isBlankOrComment(ln) {
			continue
		}
		if ln[0] == ' ' || strings.HasPrefix(ln, "- ") || ln == "-" {
			return fmErr(no, "unexpected-indent")
		}
		key, rest, ok := splitKey(ln, st)
		if !ok {
			return fmErr(no, "bad-key")
		}
		if key == "<<" {
			return fmErr(no, "merge-key")
		}
		if _, dup := m[key]; dup {
			return fmErr(no, "duplicate-key")
		}
		v := fmValue{}
		if rest == "" {
			// A block list may follow; anything else indented is nesting.
			j := i + 1
			for ; j < len(lines); j++ {
				st.tick()
				n := lines[j]
				if isBlankOrComment(n) {
					continue
				}
				if !(n[0] == ' ' || strings.HasPrefix(n, "- ") || n == "-") {
					break
				}
				item := strings.TrimLeft(n, " ")
				if item != "-" && !strings.HasPrefix(item, "- ") {
					v.rule = refuse(j+2, "nested-value")
					continue
				}
				v.isList = true
				if len(v.list) >= MaxListItems {
					v.rule = refuse(j+2, "list-too-long")
					continue
				}
				s, r := scalarValue(strings.TrimPrefix(item, "-"), st)
				if r != "" {
					v.rule = refuse(j+2, r)
					continue
				}
				v.list = append(v.list, s)
			}
			i = j - 1
		} else {
			switch rest[0] {
			case '[':
				items, r := inlineList(rest, st)
				v.isList, v.list = true, items
				if r != "" {
					v.rule = refuse(no, r)
				}
			default:
				s, r := scalarValue(rest, st)
				v.scalar = s
				if r != "" {
					v.rule = refuse(no, r)
				}
				// A block scalar (| or >) owns the indented and blank lines
				// under it. Its value stays refused, but those lines are
				// skipped here, so they are not read as a structural error
				// and the file's other keys stay usable. Backlog.md writes
				// any long title this way (title: >- and folded lines).
				if r == "block-scalar" {
					j := i + 1
					for ; j < len(lines); j++ {
						st.tick()
						if n := lines[j]; n != "" && n[0] != ' ' {
							break
						}
					}
					i = j - 1
				}
			}
		}
		m[key] = v
	}
	if first != nil {
		return FrontMatter{m: m}, first
	}
	return FrontMatter{m: m}, nil
}

// splitFrontMatter returns the lines between the two "---" lines, or a rule
// and the line it concerns.
func splitFrontMatter(data []byte, st *steps) (lines []string, rule string, at int) {
	if len(data) == 0 {
		return nil, "empty", 1
	}
	pos, no := 0, 0
	for pos < len(data) {
		st.tick()
		no++
		end := min(len(data), pos+MaxLineBytes+2)
		i := bytes.IndexByte(data[pos:end], '\n')
		var raw []byte
		switch {
		case i >= 0:
			raw = data[pos : pos+i]
			pos += i + 1
		case end == len(data):
			raw, pos = data[pos:], len(data)
		default:
			return nil, "line-too-long", no
		}
		raw = bytes.TrimSuffix(raw, []byte{'\r'})
		if len(raw) > MaxLineBytes {
			return nil, "line-too-long", no
		}
		if no == 1 {
			if string(raw) != "---" {
				return nil, "no-opening", 1
			}
			continue
		}
		if string(raw) == "---" {
			return lines, "", 0
		}
		if pos > MaxFrontMatterBytes {
			return nil, "no-closing", no
		}
		if !utf8.Valid(raw) {
			return nil, "invalid-utf8", no
		}
		if indent := len(raw) - len(bytes.TrimLeft(raw, " \t")); bytes.IndexByte(raw[:indent], '\t') >= 0 {
			return nil, "tab-indent", no
		}
		lines = append(lines, string(raw))
	}
	return nil, "no-closing", no
}

func isBlankOrComment(s string) bool {
	t := strings.TrimLeft(s, " ")
	return t == "" || t[0] == '#'
}

// splitKey splits "key: value" at the first colon that ends the key. The
// value comes back trimmed and without a trailing comment.
func splitKey(ln string, st *steps) (key, rest string, ok bool) {
	for i := 0; i < len(ln); i++ {
		st.tick()
		c := ln[i]
		if c == ':' && (i+1 == len(ln) || ln[i+1] == ' ') {
			key = strings.TrimSpace(ln[:i])
			if key == "" || strings.ContainsAny(key[:1], "&*!|>{[\"'#?%@`") {
				return "", "", false
			}
			rest = strings.TrimSpace(ln[i+1:])
			if rest != "" && rest[0] == '#' {
				rest = ""
			}
			return key, rest, true
		}
	}
	return "", "", false
}

// scalarValue reads one plain, single quoted or double quoted scalar and
// refuses anchors, aliases, tags, block scalars and flow maps.
func scalarValue(s string, st *steps) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '&', '*', '!':
		return "", "anchor-alias-or-tag"
	case '|', '>':
		return "", "block-scalar"
	case '{':
		return "", "flow-map"
	case '[':
		return "", "nested-value"
	case '"', '\'':
		v, rest, ok := quoted(s, st)
		if !ok {
			return "", "bad-quote"
		}
		if rest = strings.TrimSpace(rest); rest != "" && rest[0] != '#' {
			return "", "bad-quote"
		}
		return v, ""
	}
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s, ""
}

// quoted reads the quoted scalar at the start of s and returns the text after
// its closing quote.
func quoted(s string, st *steps) (val, rest string, ok bool) {
	q := s[0]
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		st.tick()
		c := s[i]
		switch {
		case q == '\'' && c == '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return b.String(), s[i+1:], true
		case q == '"' && c == '"':
			return b.String(), s[i+1:], true
		case q == '"' && c == '\\':
			if i+1 >= len(s) {
				return "", "", false
			}
			i++
			switch s[i] {
			case '"', '\\', '/':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", "", false
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", false
}

// inlineList reads "[a, "b c"]". Nested lists and maps are refused.
func inlineList(s string, st *steps) ([]string, string) {
	out := []string{}
	body := strings.TrimSpace(s[1:])
	for {
		st.tick()
		body = strings.TrimSpace(body)
		if body == "" {
			return nil, "bad-list"
		}
		if body[0] == ']' {
			if r := strings.TrimSpace(body[1:]); r != "" && r[0] != '#' {
				return nil, "bad-list"
			}
			return out, ""
		}
		var item string
		switch body[0] {
		case '[', '{':
			return nil, "nested-value"
		case '&', '*', '!', '|', '>':
			return nil, "anchor-alias-or-tag"
		case '"', '\'':
			v, rest, ok := quoted(body, st)
			if !ok {
				return nil, "bad-quote"
			}
			item, body = v, strings.TrimSpace(rest)
		default:
			i := strings.IndexAny(body, ",]")
			if i < 0 {
				return nil, "bad-list"
			}
			item, body = strings.TrimSpace(body[:i]), body[i:]
		}
		if len(out) >= MaxListItems {
			return nil, "list-too-long"
		}
		out = append(out, item)
		switch {
		case strings.HasPrefix(body, ","):
			body = body[1:]
		case strings.HasPrefix(body, "]"):
		default:
			return nil, "bad-list"
		}
	}
}
