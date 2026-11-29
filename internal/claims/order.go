// SPDX-License-Identifier: Apache-2.0

package claims

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// BucketNone is the bucket of a task with no priority. Buckets are 0 to 4.
const BucketNone = 4

// IssueBucket returns the lowest bucket among labels "priority: p0" to
// "priority: p3" (case-insensitive, the space after the colon optional).
func IssueBucket(labels []string) int {
	best := BucketNone
	for _, l := range labels {
		rest, ok := strings.CutPrefix(asciiLower(l), "priority:")
		if !ok {
			continue
		}
		rest = strings.TrimPrefix(rest, " ")
		if len(rest) == 2 && rest[0] == 'p' && rest[1] >= '0' && rest[1] <= '3' {
			best = min(best, int(rest[1]-'0'))
		}
	}
	return best
}

// BacklogBucket maps a Backlog.md priority by its position in configured
// (default high, medium, low): position 0 is bucket 1, 1 is 2, later is 3.
// An empty or unknown priority is BucketNone.
func BacklogBucket(priority string, configured []string) int {
	if len(configured) == 0 {
		configured = []string{"high", "medium", "low"}
	}
	p := asciiLower(priority)
	if p == "" {
		return BucketNone
	}
	for i, c := range configured {
		if asciiLower(c) == p {
			return min(i+1, 3)
		}
	}
	return BucketNone
}

// Candidate is one task next may offer. ID is the source's own id.
type Candidate struct {
	Key, Source, ID string
	Bucket          int
	Ordinal         *float64
	CreatedAt       time.Time
}

// idTail splits id at its last '-' and parses the tail as dotted integers,
// returned as digit strings without leading zeros. An id with no '-' is its
// own tail, so it counts only when it is made of digits and dots.
func idTail(id string) ([]string, bool) {
	i := strings.LastIndexByte(id, '-')
	if i == len(id)-1 {
		return nil, false
	}
	parts := strings.Split(id[i+1:], ".")
	for j, p := range parts {
		if p == "" {
			return nil, false
		}
		for k := 0; k < len(p); k++ {
			if p[k] < '0' || p[k] > '9' {
				return nil, false
			}
		}
		parts[j] = strings.TrimLeft(p, "0")
	}
	return parts, true
}

// cmpNum compares two digit strings without leading zeros as numbers.
func cmpNum(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// CompareIDs orders two source ids: numeric tails first, compared element by
// element as numbers; an id with no numeric tail sorts after one with; equal
// tails fall back to the whole id in byte order.
func CompareIDs(a, b string) int {
	ta, oka := idTail(a)
	tb, okb := idTail(b)
	switch {
	case oka && !okb:
		return -1
	case !oka && okb:
		return 1
	case oka && okb:
		for i := 0; i < len(ta) && i < len(tb); i++ {
			if c := cmpNum(ta[i], tb[i]); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(len(ta), len(tb)); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

// CompareCandidates is a total, deterministic order: bucket, then the
// position of Source in sources (unlisted last, then by name), then Ordinal
// ascending (set before unset), then CreatedAt ascending (zero last), then
// CompareIDs, then Key.
func CompareCandidates(a, b Candidate, sources []string) int {
	if c := cmp.Compare(a.Bucket, b.Bucket); c != 0 {
		return c
	}
	pos := func(s string) int {
		if i := slices.Index(sources, s); i >= 0 {
			return i
		}
		return len(sources)
	}
	if c := cmp.Compare(pos(a.Source), pos(b.Source)); c != 0 {
		return c
	}
	if c := strings.Compare(a.Source, b.Source); c != 0 {
		return c
	}
	switch {
	case a.Ordinal != nil && b.Ordinal == nil:
		return -1
	case a.Ordinal == nil && b.Ordinal != nil:
		return 1
	case a.Ordinal != nil && b.Ordinal != nil:
		if c := cmp.Compare(*a.Ordinal, *b.Ordinal); c != 0 {
			return c
		}
	}
	switch {
	case a.CreatedAt.IsZero() && !b.CreatedAt.IsZero():
		return 1
	case !a.CreatedAt.IsZero() && b.CreatedAt.IsZero():
		return -1
	case !a.CreatedAt.IsZero():
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
	}
	if c := CompareIDs(a.ID, b.ID); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}

// SortCandidates sorts cs in place with CompareCandidates.
func SortCandidates(cs []Candidate, sources []string) {
	slices.SortStableFunc(cs, func(a, b Candidate) int { return CompareCandidates(a, b, sources) })
}
