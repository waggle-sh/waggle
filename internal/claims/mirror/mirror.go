// SPDX-License-Identifier: Apache-2.0

// Package mirror writes a claim onto its GitHub issue: one sticky comment, the
// claimed label and an assignee. The claim ref is the truth; the issue is a
// window onto it, written and never read back for claim state. Nothing here can
// fail a claim: Apply returns warnings, never an error.
package mirror

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/waggle-sh/waggle/internal/claims"
)

// Kind is what happened to a claim.
type Kind string

// The six events.
const (
	Claimed   Kind = "claimed"
	Scoped    Kind = "scoped"
	Renewed   Kind = "renewed"
	Released  Kind = "released"
	BackedOff Kind = "backed-off"
	TakenOver Kind = "taken-over"
)

// Event is one claim event. Rec is the record after the write; for Released and
// BackedOff it is the record that was deleted. Prev is the old record of a
// Renewed or TakenOver. OID is the claim commit. Reason is the log reason of a
// release: released, merged or backed-off.
type Event struct {
	Kind   Kind
	Rec    claims.Record
	Prev   *claims.Record
	OID    string
	Reason string
	Now    time.Time
}

// Comment and Issue are the shapes the writer returns. They are aliases of the
// unnamed structs behind forge.IssueComment and forge.IssueInfo, so a
// forge.IssueWriter is an Issues with no adapter and this package imports no
// forge.
type (
	Comment = struct {
		ID           int64
		Author, Body string
	}
	Issue = struct {
		Number              int
		Open                bool
		Author, Title, Body string
		Labels, Assignees   []string
	}
)

// Issues is what Apply needs of GitHub. forge.IssueWriter satisfies it.
type Issues interface {
	Login(ctx context.Context) (string, error)
	ListIssueComments(ctx context.Context, n int) ([]Comment, bool, error)
	CreateIssueComment(ctx context.Context, n int, body string) (int64, error)
	EditIssueComment(ctx context.Context, id int64, body string) error
	DeleteIssueComment(ctx context.Context, id int64) error
	AddIssueLabel(ctx context.Context, n int, label string) error
	RemoveIssueLabel(ctx context.Context, n int, label string) error
	AddAssignee(ctx context.Context, n int, login string) (assigned bool, err error)
	RemoveAssignee(ctx context.Context, n int, login string) error
	GetIssue(ctx context.Context, n int) (Issue, error)
	FindIssue(ctx context.Context, label, marker string) (Issue, bool, error)
}

// Options is empty in this phase; window issues are found, never created.
type Options struct{}

// Mirror applies events for one command. It caches the writer's login.
type Mirror struct {
	api   Issues
	login string
}

// New returns a Mirror over api.
func New(api Issues, _ Options) *Mirror { return &Mirror{api: api} }

// Result is what Apply did. Issue is the issue written (0 for none). Warnings
// are fixed strings naming an operation, never remote text.
type Result struct {
	Issue    int
	Warnings []string
}

// driftLimit is how far the shown expiry may lag a renewed claim before the
// sticky is rewritten.
const driftLimit = 30 * time.Minute

func fold(a, b string) bool { return strings.EqualFold(a, b) }

// Apply turns one claim event into issue calls. It never returns an error: a
// failed call is a warning and the next call still runs.
func (m *Mirror) Apply(ctx context.Context, ev Event) Result {
	var res Result
	warn := func(s string) { res.Warnings = append(res.Warnings, s) }
	rec := ev.Rec
	if rec.Key == "" || claims.IsHiveKey(rec.Key) {
		return res
	}
	if m.login == "" {
		l, err := m.api.Login(ctx)
		if err != nil || l == "" {
			warn("read the login failed")
			return res
		}
		m.login = l
	}
	n := m.target(ctx, rec, warn)
	if n == 0 {
		return res
	}
	res.Issue = n
	all, capped, err := m.api.ListIssueComments(ctx, n)
	if err != nil {
		warn("list comments failed")
		return res
	}
	own := m.stickies(all, rec.Key)
	for _, d := range own[min(1, len(own)):] {
		if m.api.DeleteIssueComment(ctx, d.ID) != nil {
			warn("delete a duplicate comment failed")
		}
	}
	var sticky *Comment
	if len(own) > 0 {
		sticky = &own[0]
	}
	switch ev.Kind {
	case Released, BackedOff:
		if sticky != nil {
			m.release(ctx, n, ev, *sticky, warn)
		}
	case Renewed:
		if sticky != nil {
			m.renew(ctx, ev, *sticky, warn)
		}
	case Claimed, Scoped, TakenOver:
		if sticky == nil && capped {
			warn("the comment list was cut at the page cap; no sticky was written")
			return res
		}
		m.hold(ctx, n, ev, sticky, warn)
	}
	return res
}

// target is the issue to write: the number in the task id of a GitHub claim, or
// the window issue of a Backlog.md claim found by its marker and its author.
// Rec.Issue is never used. 0 means none.
func (m *Mirror) target(ctx context.Context, rec claims.Record, warn func(string)) int {
	switch rec.Source {
	case claims.SourceGitHub:
		t := strings.TrimPrefix(rec.Task, "#")
		n, err := strconv.Atoi(t)
		if err != nil || n <= 0 || strconv.Itoa(n) != t {
			warn("the claim has no issue number")
			return 0
		}
		return n
	case claims.SourceBacklog:
		w, found, err := m.api.FindIssue(ctx, WindowLabel, WindowMarker(rec.Key))
		if err != nil {
			warn("find the window issue failed")
		}
		if err != nil || !found || !fold(w.Author, m.login) {
			return 0
		}
		return w.Number
	}
	return 0
}

// stickies are the comments this login wrote whose first line is the marker of
// key, smallest id first. A marker from anyone else is ignored.
func (m *Mirror) stickies(all []Comment, key string) []Comment {
	var out []Comment
	for _, c := range all {
		first, _, _ := strings.Cut(c.Body, "\n")
		if strings.TrimSuffix(first, "\r") == Marker(key) && fold(c.Author, m.login) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Comment) int { return int(a.ID - b.ID) })
	return out
}

// hold writes a claim that is held: the sticky first, then the label, then the
// assignee. Waggle assigns only on a first sticky or a new holder, and records
// the login only when GitHub says it assigned it and it was not assigned before.
func (m *Mirror) hold(ctx context.Context, n int, ev Event, sticky *Comment, warn func(string)) {
	rec := ev.Rec
	var assigned string
	if sticky != nil {
		if sh, ok := ParseShown(sticky.Body); ok {
			assigned = sh.Assigned
		}
	}
	if ev.Kind == TakenOver && assigned != "" && !fold(assigned, rec.Holder) {
		if m.api.RemoveAssignee(ctx, n, assigned) != nil {
			warn("remove the old assignee failed")
		}
		assigned = ""
	}
	want := sticky == nil || ((ev.Kind == Claimed || ev.Kind == TakenOver) && !fold(assigned, rec.Holder))
	shown := Shown{Assigned: assigned, Expires: rec.EffectiveExpiry()}
	var id int64
	if sticky != nil {
		id = sticky.ID
		if m.api.EditIssueComment(ctx, id, RenderComment(ev, shown)) != nil {
			warn("edit the comment failed")
		}
	} else {
		var err error
		if id, err = m.api.CreateIssueComment(ctx, n, RenderComment(ev, shown)); err != nil {
			warn("create the comment failed")
			want = false // the assignee could not be recorded
		}
	}
	if m.api.AddIssueLabel(ctx, n, ClaimedLabel) != nil {
		warn("add the label failed")
	}
	if !want {
		return
	}
	info, err := m.api.GetIssue(ctx, n)
	if err != nil {
		warn("read the issue failed")
		return
	}
	if slices.ContainsFunc(info.Assignees, func(a string) bool { return fold(a, rec.Holder) }) {
		return // Waggle did not set it, so Waggle never removes it
	}
	ok, err := m.api.AddAssignee(ctx, n, rec.Holder)
	switch {
	case err != nil:
		warn("assign the issue failed")
	case ok:
		shown.Assigned = rec.Holder
		if m.api.EditIssueComment(ctx, id, RenderComment(ev, shown)) != nil {
			warn("edit the comment failed")
		}
	}
}

// release rewrites the sticky as released, removes the label and removes the
// assignee only when the sticky says Waggle set it. It never creates a sticky.
func (m *Mirror) release(ctx context.Context, n int, ev Event, sticky Comment, warn func(string)) {
	sh, ok := ParseShown(sticky.Body)
	if m.api.EditIssueComment(ctx, sticky.ID, RenderComment(ev, Shown{})) != nil {
		warn("edit the comment failed")
	}
	if m.api.RemoveIssueLabel(ctx, n, ClaimedLabel) != nil {
		warn("remove the label failed")
	}
	if ok && sh.Assigned != "" && m.api.RemoveAssignee(ctx, n, sh.Assigned) != nil {
		warn("remove the assignee failed")
	}
}

// renew rewrites the sticky only when its shown expiry is more than driftLimit
// behind the renewed claim's. A claim with no sticky is left alone.
func (m *Mirror) renew(ctx context.Context, ev Event, sticky Comment, warn func(string)) {
	exp := ev.Rec.EffectiveExpiry()
	sh, ok := ParseShown(sticky.Body)
	if ok && !sh.Expires.IsZero() && exp.Sub(sh.Expires) <= driftLimit {
		return
	}
	if !ok {
		sh = Shown{}
	}
	sh.Expires = exp
	if m.api.EditIssueComment(ctx, sticky.ID, RenderComment(ev, sh)) != nil {
		warn("edit the comment failed")
	}
}
