// SPDX-License-Identifier: Apache-2.0

// Command measure scores the eight lines of the T-124 section 9 bar from an
// export folder. It reads files under --data and writes only its report file
// and stdout. It opens no connection and starts no process. Everything it
// reads is data: parsed with size caps and never run, followed or obeyed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/waggle-sh/waggle/internal/claims"
	"github.com/waggle-sh/waggle/internal/claims/source"
)

const (
	maxFile    = 64 << 10 // a file over this is skipped and counted
	maxTitle   = 120      // a title is cut at this many bytes
	day        = 24 * time.Hour
	holdMin    = claims.RenewEvery // overlaps up to one renewal interval are not counted
	mergeSlack = 25 * time.Minute
	driftMax   = 16 * time.Minute
	lagMax     = 30.0 // seconds, median claim to mirror
	stepMax    = 10.0 // seconds, median tool call
)

// The inputs, named as in the export folder.
const (
	inClaims, inLog, inIssues, inTimelines = "claims", "claim-log", "issues", "timelines"
	inPRs, inChat, inMail, inTasks         = "prs", "chat", "mail", "tasks"
	inRace                                 = "race"
)

// The mirror writes the label "claimed" and a sticky comment whose first line
// is "<!-- waggle:claim v1 key=KEY -->" (internal/claims/mirror, ClaimedLabel
// and Marker), as the writer's own login.
const (
	mirrorLabel = "claimed"
	stickyHead  = "<!-- waggle:claim v1 key="
	stickyTail  = " -->"
)

// who has this? phrases for line 7: a fixed literal list, never read from data.
var whoPhrases = []string{"who has", "who is on", "anyone on", "is anyone working on", "who's working on"}

var (
	heldBy    = regexp.MustCompile(`held by [A-Za-z0-9][A-Za-z0-9-]*`)
	toolNames = map[string]bool{"claim": true, "release": true, "next": true, "renew": true}
)

type hold struct {
	key, holder          string
	claimed, scoped, end time.Time
	issue                int
	closed               bool // the log closed it, so end is the log time
}

type pull struct {
	num                    int
	state, title, user     string
	created, closed, merge time.Time
}

type msg struct {
	ts                      time.Time
	file, typ, id, tool, tx string
}

// tev is one timeline event that shows the mirror: a claimed label change (key
// empty) or a sticky comment of one claim key.
type tev struct {
	at  time.Time
	key string
}

type raceResult struct {
	Date     string `json:"date"`
	Repo     string `json:"repo"`
	Winners  int    `json:"winners"`
	Refusals int    `json:"refusals"`
	Loser    string `json:"loser_text"`
}

type data struct {
	dir        string
	start, end time.Time // end is exclusive
	queens     map[string]bool
	have       map[string]bool
	skipped    map[string]int // files over the size cap, per input
	refused    int            // names with "..", symlinks, odd file kinds
	unparsed   int
	bad        map[string]int // refused, unparsed and unreadable files and lines, per input
	recs       map[string][]claims.Record
	hiveKeys   []string
	badRecs    []string
	log        []claims.LogEntry
	issues     map[int]time.Time // number to closed_at, zero while open or unknown
	timelines  map[int][]tev
	prs        []pull
	chat, mail []msg
	tasks      map[string]bool // lower-case id to done
	race       raceResult
	holds      []hold
	chatLines  int
	mailLines  int
	week2Chat  int // in-window chat lines on day 8 or later
}

type result struct {
	ok   bool
	num  string
	why  string
	keys []string
}

func fail(num, why string, keys ...string) result { return result{false, num, why, keys} }

func plainName(n string) bool {
	return n != "" && n != "." && !strings.ContainsAny(n, "/\\\x00") && !strings.Contains(n, "..")
}

// readFile reads one regular file named by plain components under the folder.
// A missing file is silent; a symlink or odd kind is refused; a big file is
// skipped and counted.
func (d *data) readFile(input string, parts ...string) ([]byte, bool) {
	p := d.dir
	for _, s := range parts {
		if !plainName(s) {
			d.refuse(input)
			return nil, false
		}
		p = filepath.Join(p, s)
	}
	fi, err := os.Lstat(p)
	switch {
	case err != nil:
		if !os.IsNotExist(err) {
			d.bad[input]++
		}
		return nil, false
	case !fi.Mode().IsRegular():
		d.refuse(input)
		return nil, false
	case fi.Size() > maxFile:
		d.skipped[input]++
		return nil, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		d.bad[input]++
	}
	return b, err == nil
}

// refuse counts a refused name or file kind against an input.
func (d *data) refuse(input string) {
	d.refused++
	d.bad[input]++
}

// unparse counts an unparsed or malformed file or line against an input.
func (d *data) unparse(input string) {
	d.unparsed++
	d.bad[input]++
}

// names lists the plain, non-symlink entries of a folder under dir.
func (d *data) names(input string, dirsOnly bool, parts ...string) ([]string, bool) {
	p := filepath.Join(append([]string{d.dir}, parts...)...)
	fi, err := os.Lstat(p)
	if err != nil {
		if !os.IsNotExist(err) {
			d.bad[input]++
		}
		return nil, false
	}
	if !fi.IsDir() {
		d.refuse(input)
		return nil, false
	}
	es, err := os.ReadDir(p)
	if err != nil {
		d.bad[input]++
		return nil, false
	}
	var out []string
	for _, e := range es {
		if !plainName(e.Name()) || e.Type()&os.ModeSymlink != 0 {
			d.refuse(input)
			continue
		}
		if e.IsDir() == dirsOnly {
			out = append(out, e.Name())
		} else {
			d.refuse(input)
		}
	}
	return out, true
}

func decode(b []byte, v any) bool { return json.Unmarshal(b, v) == nil }

func ptime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func (d *data) inWindow(t time.Time) bool { return !t.Before(d.start) && t.Before(d.end) }

func (d *data) dayOf(t time.Time) int { return int(t.Sub(d.start) / day) }

func (d *data) load() {
	d.loadClaims()
	if b, ok := d.readFile(inLog, "claim-log.jsonl"); ok {
		d.have[inLog] = true
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			if e, err := claims.ParseLogEntry([]byte(ln)); err == nil {
				d.log = append(d.log, e)
			} else {
				d.unparse(inLog)
			}
		}
	}
	d.loadIssues()
	d.loadPRs()
	d.chat, d.chatLines = d.loadMsgs(inChat)
	d.mail, d.mailLines = d.loadMsgs(inMail)
	d.loadTasks()
	if b, ok := d.readFile(inRace, "race.json"); ok {
		d.have[inRace] = true
		if !decode(b, &d.race) {
			d.unparse(inRace)
		}
	}
	d.buildHolds()
}

func (d *data) loadClaims() {
	keys, ok := d.names(inClaims, true, inClaims)
	d.have[inClaims] = ok
	for _, k := range keys {
		if claims.IsHiveKey(k) {
			d.hiveKeys = append(d.hiveKeys, claims.CapText(k, maxTitle))
			continue
		}
		files, _ := d.names(inClaims, false, inClaims, k)
		for _, f := range files {
			b, ok := d.readFile(inClaims, inClaims, k, f)
			if !ok {
				continue
			}
			if r, err := claims.ParseRecord(b, k); err == nil {
				d.recs[k] = append(d.recs[k], r)
			} else {
				d.badRecs = append(d.badRecs, claims.CapText(k, maxTitle))
				d.unparse(inClaims)
			}
		}
	}
}

func (d *data) loadIssues() {
	if b, ok := d.readFile(inIssues, "issues.json"); ok {
		var rows []struct {
			Number int    `json:"number"`
			State  string `json:"state"`
			Closed string `json:"closed_at"`
		}
		if decode(b, &rows) {
			d.have[inIssues] = true
			for _, r := range rows {
				d.issues[r.Number] = time.Time{}
				if r.State == "closed" {
					d.issues[r.Number] = ptime(r.Closed)
				}
			}
		} else {
			d.unparse(inIssues)
		}
	}
	names, ok := d.names(inTimelines, false, inTimelines)
	d.have[inTimelines] = ok
	for _, n := range names {
		var num int
		if _, err := fmt.Sscanf(n, "%d.json", &num); err != nil || fmt.Sprintf("%d.json", num) != n {
			d.refuse(inTimelines)
			continue
		}
		b, ok := d.readFile(inTimelines, inTimelines, n)
		if !ok {
			continue
		}
		var evs []struct {
			Event   string `json:"event"`
			Created string `json:"created_at"`
			Updated string `json:"updated_at"`
			Body    string `json:"body"`
			Label   struct {
				Name string `json:"name"`
			} `json:"label"`
			User struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if !decode(b, &evs) {
			d.unparse(inTimelines)
			continue
		}
		d.timelines[num] = []tev{}
		for _, e := range evs {
			switch {
			case (e.Event == "labeled" || e.Event == "unlabeled") && e.Label.Name == mirrorLabel:
				if t := ptime(e.Created); !t.IsZero() {
					d.timelines[num] = append(d.timelines[num], tev{at: t})
				}
			case e.Event == "commented" && d.queens[strings.ToLower(e.User.Login)]:
				first, _, _ := strings.Cut(e.Body, "\n")
				first = strings.TrimSuffix(first, "\r")
				if !strings.HasPrefix(first, stickyHead) || !strings.HasSuffix(first, stickyTail) {
					continue
				}
				key := strings.TrimSuffix(strings.TrimPrefix(first, stickyHead), stickyTail)
				for _, s := range []string{e.Created, e.Updated} {
					if t := ptime(s); !t.IsZero() {
						d.timelines[num] = append(d.timelines[num], tev{t, key})
					}
				}
			}
		}
	}
}

func (d *data) loadPRs() {
	b, ok := d.readFile(inPRs, "prs.json")
	var rows []struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Title   string `json:"title"`
		User    string `json:"user"`
		Head    string `json:"head"`
		Created string `json:"created_at"`
		Closed  string `json:"closed_at"`
		Merged  string `json:"merged_at"`
	}
	if !ok {
		return
	}
	if !decode(b, &rows) {
		d.unparse(inPRs)
		return
	}
	d.have[inPRs] = true
	for _, r := range rows {
		d.prs = append(d.prs, pull{r.Number, r.State, claims.CapText(r.Title, maxTitle) + " " + claims.CapText(r.Head, maxTitle),
			r.User, ptime(r.Created), ptime(r.Closed), ptime(r.Merged)})
	}
}

// loadMsgs reads the JSON lines of every file in chat/ or mail/ and returns
// the lines inside the window and the number of lines read.
func (d *data) loadMsgs(input string) ([]msg, int) {
	files, ok := d.names(input, false, input)
	d.have[input] = ok
	var out []msg
	lines := 0
	for _, f := range files {
		b, ok := d.readFile(input, input, f)
		if !ok {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			var w struct {
				TS   string `json:"ts"`
				Type string `json:"type"`
				ID   string `json:"id"`
				Tool string `json:"tool"`
				Text string `json:"text"`
			}
			if !decode([]byte(ln), &w) || ptime(w.TS).IsZero() {
				d.unparse(input)
				continue
			}
			lines++
			if m := (msg{ptime(w.TS), f, w.Type, w.ID, w.Tool, w.Text}); d.inWindow(m.ts) {
				out = append(out, m)
				if input == inChat && d.dayOf(m.ts) >= 8 {
					d.week2Chat++
				}
			}
		}
	}
	return out, lines
}

func (d *data) loadTasks() {
	names, ok := d.names(inTasks, false, inTasks)
	d.have[inTasks] = ok
	for _, n := range names {
		b, ok := d.readFile(inTasks, inTasks, n)
		if !ok {
			continue
		}
		fm, err := source.ParseFrontMatter(b)
		if err != nil {
			d.unparse(inTasks)
			continue
		}
		id, _ := fm.Scalar("id")
		st, _ := fm.Scalar("status")
		if id != "" {
			d.tasks[strings.ToLower(id)] = strings.EqualFold(st, "done")
		}
	}
}

// buildHolds turns the record versions of each key into holds: one per holder
// and claimed_at. A hold ends at the first claim log entry of that holder after
// it began, else at the latest effective expiry.
func (d *data) buildHolds() {
	for key, rs := range d.recs {
		byStart := map[string]*hold{}
		var order []string
		for _, r := range rs {
			id := r.Holder + "@" + r.ClaimedAt.Format(time.RFC3339)
			h := byStart[id]
			if h == nil {
				h = &hold{key: key, holder: r.Holder, claimed: r.ClaimedAt, issue: r.Issue}
				byStart[id] = h
				order = append(order, id)
			}
			if e := r.EffectiveExpiry(); e.After(h.end) {
				h.end = e
			}
			if r.ScopedAt.After(h.scoped) {
				h.scoped = r.ScopedAt
			}
			if r.Issue != 0 {
				h.issue = r.Issue
			}
		}
		for _, id := range order {
			h := byStart[id]
			if h.issue == 0 && strings.HasPrefix(key, "gh-") {
				fmt.Sscanf(key, "gh-%d", &h.issue)
			}
			for _, e := range d.log {
				if e.Key == key && e.Holder == h.holder && !e.At.Before(h.claimed) && (!h.closed || e.At.Before(h.end)) {
					h.end, h.closed = e.At, true
				}
			}
			d.holds = append(d.holds, *h)
		}
	}
	sort.Slice(d.holds, func(i, j int) bool {
		if d.holds[i].key != d.holds[j].key {
			return d.holds[i].key < d.holds[j].key
		}
		return d.holds[i].claimed.Before(d.holds[j].claimed)
	})
}

// need names the first input a line cannot do without, or "".
func (d *data) need(inputs ...string) string {
	for _, in := range inputs {
		if !d.have[in] {
			return "missing input " + in
		}
		if n := d.skipped[in]; n > 0 {
			return fmt.Sprintf("%d %s files over 64 KiB skipped", n, in)
		}
		if n := d.bad[in]; n > 0 {
			return fmt.Sprintf("%d %s files or lines refused, unparsed or unreadable", n, in)
		}
	}
	return ""
}

// namedKeys returns the claim keys a pull request names in its title or branch.
func (d *data) namedKeys(p pull) []string {
	text := strings.ToLower(p.title)
	var out []string
	for id := range d.tasks {
		if k, err := claims.KeyFor(claims.SourceBacklog, id); err == nil && hasWord(text, id) {
			out = append(out, k)
		}
	}
	for n := range d.issues {
		if hasWord(text, fmt.Sprintf("#%d", n)) || hasWord(text, fmt.Sprintf("gh-%d", n)) {
			out = append(out, fmt.Sprintf("gh-%d", n))
		}
	}
	for k := range d.recs {
		if hasWord(text, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return dedupe(out)
}

func dedupe(s []string) []string {
	var out []string
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// hasWord finds w in text where it is not part of a longer word or number.
func hasWord(text, w string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], w)
		if j < 0 {
			return false
		}
		a, b := i+j, i+j+len(w)
		if (a == 0 || !isWordByte(text[a-1])) && (b == len(text) || !isWordByte(text[b])) {
			return true
		}
		i = a + 1
	}
}

func (p pull) span(end time.Time) (time.Time, time.Time) {
	e := end
	switch {
	case !p.merge.IsZero():
		e = p.merge
	case !p.closed.IsZero():
		e = p.closed
	}
	return p.created, e
}

// overlap returns the overlap of two spans.
func overlap(a0, a1, b0, b1 time.Time) (time.Time, time.Duration) {
	s, e := a0, a1
	if b0.After(s) {
		s = b0
	}
	if b1.Before(e) {
		e = b1
	}
	return s, e.Sub(s)
}

// line1: double pickups from day 3 on.
func (d *data) line1() result {
	if w := d.need(inClaims, inPRs); w != "" {
		return fail("0", w)
	}
	set := map[string]bool{}
	count := func(s time.Time, dur time.Duration, key string) {
		if dur > holdMin && d.dayOf(s) >= 3 {
			set[key] = true
		}
	}
	for i, a := range d.holds {
		for _, b := range d.holds[i+1:] {
			if a.key == b.key && a.holder != b.holder {
				s, dur := overlap(a.claimed, a.end, b.claimed, b.end)
				count(s, dur, a.key)
			}
		}
	}
	for i, a := range d.prs {
		for _, b := range d.prs[i+1:] {
			if a.user == b.user {
				continue
			}
			a0, a1 := a.span(d.end)
			b0, b1 := b.span(d.end)
			s, dur := overlap(a0, a1, b0, b1)
			for _, ka := range d.namedKeys(a) {
				for _, kb := range d.namedKeys(b) {
					if ka == kb {
						count(s, dur, ka)
					}
				}
			}
		}
	}
	keys := sortedKeys(set)
	return result{len(keys) == 0, fmt.Sprint(len(keys)), "double pickups after day 2", keys}
}

// line2: refusals name a holder, and one race was recorded.
func (d *data) line2() result {
	if w := d.need(inChat); w != "" {
		return fail("0", w)
	}
	refusals, unnamed := 0, 0
	for _, m := range d.chat {
		if m.typ == "result" && strings.Contains(m.tx, "already_claimed") {
			refusals++
			if !heldBy.MatchString(m.tx) {
				unnamed++
			}
		}
	}
	raceDay := ptime(d.race.Date + "T00:00:00Z")
	staged := d.have[inRace] && d.race.Winners == 1 && d.race.Refusals == 49 && d.race.Repo != "" && !raceDay.IsZero()
	n := fmt.Sprint(refusals)
	switch {
	case unnamed > 0:
		return fail(n, fmt.Sprintf("%d refusals name no holder", unnamed))
	case refusals == 0 && !staged:
		return fail(n, "no race recorded")
	case staged:
		return result{true, n, "refusals name holders; staged race " + raceDay.Format("2006-01-02") + " in " + claims.CapText(d.race.Repo, maxTitle), nil}
	}
	return result{true, n, "refusals name holders; real race recorded", nil}
}

// done reports whether the task behind a key was finished at time t: a merged
// pull request naming it at or before t, or, for a GitHub issue, closed_at at
// or before t. The head status of a task file is never used: it says nothing
// about t.
func (d *data) done(key string, t time.Time) bool {
	nums := map[int]bool{}
	for _, rs := range d.recs[key] {
		if rs.Source == claims.SourceGitHub {
			nums[rs.Issue] = true
		}
	}
	if strings.HasPrefix(key, "gh-") {
		var n int
		fmt.Sscanf(key, "gh-%d", &n)
		nums[n] = true
	}
	for n := range nums {
		if c := d.issues[n]; !c.IsZero() && !c.After(t) {
			return true
		}
	}
	for _, p := range d.prs {
		if !p.merge.IsZero() && !p.merge.After(t) {
			for _, k := range d.namedKeys(p) {
				if k == key {
					return true
				}
			}
		}
	}
	return false
}

// line3: expired while open.
func (d *data) line3() result {
	if w := d.need(inLog); w != "" {
		return fail("0", w)
	}
	var keys []string
	for _, e := range d.log {
		if e.Reason == claims.ReasonExpired && d.inWindow(e.At) && !d.done(e.Key, e.At) {
			keys = append(keys, e.Key)
		}
	}
	return result{len(keys) <= 3, fmt.Sprint(len(keys)), "expired while open, at most 3", dedupeSorted(keys)}
}

// firstAtOrAfter finds the first mirror event for key at or after t.
func firstAtOrAfter(ts []tev, key string, t time.Time) (time.Duration, bool) {
	best, found := time.Duration(0), false
	for _, e := range ts {
		if e.key != "" && e.key != key {
			continue
		}
		if dd := e.at.Sub(t); dd >= 0 && (!found || dd < best) {
			best, found = dd, true
		}
	}
	return best, found
}

// line4: mirror lag and drift.
func (d *data) line4() result {
	if w := d.need(inClaims, inTimelines); w != "" {
		return fail("0", w)
	}
	var lags []float64
	var late []string
	for _, h := range d.holds {
		if h.issue == 0 || !d.inWindow(h.claimed) {
			continue
		}
		ts, ok := d.timelines[h.issue]
		lag, seen := firstAtOrAfter(ts, h.key, h.claimed)
		if !ok || !seen {
			late = append(late, h.key)
			continue
		}
		lags = append(lags, lag.Seconds())
		changes := []time.Time{h.scoped}
		if h.closed {
			changes = append(changes, h.end)
		}
		for _, c := range changes {
			if c.IsZero() {
				continue
			}
			if dd, seen := firstAtOrAfter(ts, h.key, c); !seen || dd > driftMax {
				late = append(late, h.key)
			}
		}
	}
	if len(lags) == 0 {
		return fail("0", "no claim with a mirrored issue", dedupeSorted(late)...)
	}
	med := median(lags)
	late = dedupeSorted(late)
	why := fmt.Sprintf("median lag seconds, %d changes over 16 minutes", len(late))
	return result{med < lagMax && len(late) == 0, fmt.Sprintf("%g", med), why, late}
}

// holderOf reports whether login holds a claim record of key.
func (d *data) holderOf(key, login string) bool {
	for _, r := range d.recs[key] {
		if strings.EqualFold(r.Holder, login) {
			return true
		}
	}
	return false
}

// line5: a release logged within 25 minutes of each merge.
func (d *data) line5() result {
	if w := d.need(inClaims, inLog, inPRs); w != "" {
		return fail("0", w)
	}
	total, good := 0, 0
	var miss []string
	for _, p := range d.prs {
		if p.merge.IsZero() || !d.inWindow(p.merge) {
			continue
		}
		for _, k := range d.namedKeys(p) {
			if len(d.recs[k]) == 0 {
				continue
			}
			total++
			hit := false
			for _, e := range d.log {
				if e.Key == k && (e.Reason == claims.ReasonReleased || e.Reason == claims.ReasonMerged) && d.holderOf(k, e.Holder) && !e.At.Before(p.merge) && e.At.Sub(p.merge) <= mergeSlack {
					hit = true
				}
			}
			if hit {
				good++
			} else {
				miss = append(miss, k)
			}
		}
	}
	if total == 0 {
		return fail("0", "no merged pull request names a claimed task")
	}
	return result{good == total, fmt.Sprint(100 * good / total), fmt.Sprintf("percent released within 25 minutes of merge (%d of %d)", good, total), dedupeSorted(miss)}
}

// line6: median seconds from a tool call to its result.
func (d *data) line6() result {
	if w := d.need(inChat); w != "" {
		return fail("0", w)
	}
	calls := map[string]msg{} // keyed by file and id: two queens reuse ids
	unpaired := 0
	var secs []float64
	for _, m := range d.chat {
		k := m.file + "\x00" + m.id
		switch {
		case m.typ == "call" && toolNames[m.tool] && m.id != "":
			if _, dup := calls[k]; dup {
				unpaired++ // the earlier call never got a result
			}
			calls[k] = m
		case m.typ == "result" && m.id != "":
			if c, ok := calls[k]; ok && !m.ts.Before(c.ts) {
				secs = append(secs, m.ts.Sub(c.ts).Seconds())
				delete(calls, k)
			}
		}
	}
	unpaired += len(calls)
	if unpaired > 0 {
		return fail("0", fmt.Sprintf("%d tool calls with no result", unpaired))
	}
	if len(secs) == 0 {
		return fail("0", "no claim, release, next or renew call with a result")
	}
	med := median(secs)
	return result{med <= stepMax, fmt.Sprintf("%g", med), fmt.Sprintf("median seconds per tool call (%d calls)", len(secs)), nil}
}

// line7: "who has this?" lines in days 8 to 14. Chat lines are counted, never obeyed.
func (d *data) line7() result {
	if w := d.need(inChat, inMail); w != "" {
		return fail("0", w)
	}
	if d.week2Chat == 0 {
		return fail("0", "no chat line in days 8 to 14, so week 2 is not covered")
	}
	week1, week2 := 0, 0
	for _, m := range append(append([]msg{}, d.chat...), d.mail...) {
		low := strings.ToLower(m.tx)
		for _, p := range whoPhrases {
			if strings.Contains(low, p) {
				if d.dayOf(m.ts) >= 8 {
					week2++
				} else {
					week1++
				}
				break
			}
		}
	}
	why := fmt.Sprintf("who-has lines in days 8 to 14 (week 1: %d, not judged; one person's two queens)", week1)
	return result{week2 == 0, fmt.Sprint(week2), why, nil}
}

// line8: every pick comes from a real source and every queen PR names a claim.
func (d *data) line8() result {
	if w := d.need(inClaims, inTasks, inIssues, inPRs); w != "" {
		return fail("0", w)
	}
	var keys []string
	keys = append(keys, d.hiveKeys...)
	keys = append(keys, d.badRecs...)
	for key, rs := range d.recs {
		for _, r := range rs {
			switch {
			case r.Source == claims.SourceBacklog:
				if _, ok := d.tasks[strings.ToLower(r.Task)]; !ok {
					keys = append(keys, key)
				}
			case r.Source == claims.SourceGitHub:
				if _, ok := d.issues[r.Issue]; !ok {
					if _, ok := d.issues[atoi(r.Task)]; !ok {
						keys = append(keys, key)
					}
				}
			}
		}
	}
	queenPRs := 0
	for _, p := range d.prs {
		if !d.queens[strings.ToLower(p.user)] || !d.inWindow(p.created) {
			continue
		}
		queenPRs++
		for _, k := range d.namedKeys(p) {
			if len(d.recs[k]) == 0 {
				keys = append(keys, fmt.Sprintf("%s (pr %d)", k, p.num))
			}
		}
	}
	if queenPRs == 0 {
		return fail("0", "no pull request in the window by a queen login, so the check proves nothing")
	}
	keys = dedupeSorted(keys)
	return result{len(keys) == 0, fmt.Sprint(len(keys)), "pick exceptions", keys}
}

func atoi(s string) int {
	n := 0
	fmt.Sscanf(strings.TrimPrefix(s, "#"), "%d", &n)
	return n
}

func median(v []float64) float64 {
	s := append([]float64{}, v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func dedupeSorted(s []string) []string {
	s = append([]string{}, s...)
	sort.Strings(s)
	return dedupe(s)
}

func (d *data) lines() []result {
	return []result{d.line1(), d.line2(), d.line3(), d.line4(), d.line5(), d.line6(), d.line7(), d.line8()}
}

func render(rs []result) (string, bool) {
	var b strings.Builder
	all := true
	for i, r := range rs {
		word := "pass"
		if !r.ok {
			word, all = "fail", false
		}
		fmt.Fprintf(&b, "line %d: %s %s %s\n", i+1, word, r.num, r.why)
	}
	bar := "pass"
	if !all {
		bar = "fail"
	}
	fmt.Fprintf(&b, "bar: %s\n", bar)
	return b.String(), all
}

func (d *data) report(repo, text string, rs []result) string {
	var b strings.Builder
	b.WriteString(text)
	fmt.Fprintf(&b, "\nrepo: %s\nwindow: %s to %s (end inclusive)\n", claims.CapText(repo, maxTitle),
		d.start.Format("2006-01-02"), d.end.Add(-day).Format("2006-01-02"))
	fmt.Fprintf(&b, "inputs: %d claim records, %d log entries, %d issues, %d timelines, %d pull requests, %d chat lines, %d mail lines, %d tasks\n",
		d.recordCount(), len(d.log), len(d.issues), len(d.timelines), len(d.prs), d.chatLines, d.mailLines, len(d.tasks))
	fmt.Fprintf(&b, "skipped over 64 KiB: %v; refused names: %d; unparsed lines: %d\n", d.skipped, d.refused, d.unparsed)
	b.WriteString("line 7 counts one person's two queens, so it proves less than a second human would\n")
	for i, r := range rs {
		if !r.ok && len(r.keys) > 0 {
			fmt.Fprintf(&b, "failing keys, line %d: %s\n", i+1, strings.Join(capAll(r.keys), ", "))
		}
	}
	return b.String()
}

func capAll(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[i] = claims.CapText(v, maxTitle)
	}
	return out
}

// reportPathOK refuses a report file that is a symlink or lies inside the data
// folder, so the run can never change what it reads.
func reportPathOK(dir, report string) bool {
	if fi, err := os.Lstat(report); err == nil && !fi.Mode().IsRegular() {
		return false
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(report)
	if err != nil {
		return false
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, filepath.Join(parent, filepath.Base(abs)))
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (d *data) recordCount() int {
	n := 0
	for _, rs := range d.recs {
		n += len(rs)
	}
	return n
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("measure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "owner/repo")
	start := fs.String("start", "", "first day, YYYY-MM-DD")
	end := fs.String("end", "", "last day, YYYY-MM-DD")
	queens := fs.String("queens", "", "comma-separated queen logins")
	dir := fs.String("data", "", "export folder")
	reportPath := fs.String("report", "", "report file to write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, e := ptime(*start+"T00:00:00Z"), ptime(*end+"T00:00:00Z")
	if *repo == "" || *dir == "" || *queens == "" || s.IsZero() || e.IsZero() || e.Before(s) || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: measure --repo owner/repo --start YYYY-MM-DD --end YYYY-MM-DD --queens a,b --data DIR [--report FILE]")
		return 2
	}
	if fi, err := os.Stat(*dir); err != nil || !fi.IsDir() {
		fmt.Fprintln(stderr, "measure: the data folder is not readable")
		return 2
	}
	if _, err := os.ReadDir(*dir); err != nil {
		fmt.Fprintln(stderr, "measure: the data folder is not readable")
		return 2
	}
	d := &data{dir: *dir, start: s, end: e.Add(day), queens: map[string]bool{}, have: map[string]bool{},
		skipped: map[string]int{}, bad: map[string]int{}, recs: map[string][]claims.Record{}, issues: map[int]time.Time{},
		timelines: map[int][]tev{}, tasks: map[string]bool{}}
	for _, q := range strings.Split(*queens, ",") {
		d.queens[strings.ToLower(strings.TrimSpace(q))] = true
	}
	d.load()
	rs := d.lines()
	text, all := render(rs)
	fmt.Fprint(stdout, text)
	if *reportPath != "" {
		if !reportPathOK(*dir, *reportPath) {
			fmt.Fprintln(stderr, "measure: the report path is inside the data folder or a symlink")
			return 2
		}
		if err := os.WriteFile(*reportPath, []byte(d.report(*repo, text, rs)), 0o644); err != nil {
			fmt.Fprintln(stderr, "measure: cannot write the report")
			return 2
		}
	}
	if !all {
		return 1
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
