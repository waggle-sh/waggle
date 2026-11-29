// SPDX-License-Identifier: Apache-2.0

package claims

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func TestQ1Buckets(t *testing.T) {
	for _, r := range []struct {
		labels []string
		want   int
	}{
		{[]string{"priority: p0"}, 0},
		{[]string{"Priority: P2"}, 2},
		{[]string{"priority:p3"}, 3},
		{[]string{"p1", "bug"}, BucketNone},
		{[]string{"priority: p3", "priority: p1"}, 1},
		{[]string{"priority: p4"}, BucketNone},
		{nil, BucketNone},
	} {
		if got := IssueBucket(r.labels); got != r.want {
			t.Errorf("IssueBucket(%q) = %d", r.labels, got)
		}
	}
	for _, r := range []struct {
		p    string
		conf []string
		want int
	}{
		{"high", nil, 1}, {"Medium", nil, 2}, {"low", nil, 3}, {"", nil, 4}, {"urgent", nil, 4},
		{"critical", []string{"critical", "high", "normal", "low"}, 1},
		{"high", []string{"critical", "high", "normal", "low"}, 2},
		{"normal", []string{"critical", "high", "normal", "low"}, 3},
		{"low", []string{"critical", "high", "normal", "low"}, 3},
	} {
		if got := BacklogBucket(r.p, r.conf); got != r.want {
			t.Errorf("BacklogBucket(%q, %v) = %d", r.p, r.conf, got)
		}
	}
}

func f64(f float64) *float64 { return &f }

func qTable() []Candidate {
	d := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	return []Candidate{
		{Key: "bl-a", Source: "backlog", ID: "task-4.10", Bucket: 1},
		{Key: "bl-b", Source: "backlog", ID: "task-4.2", Bucket: 1},
		{Key: "bl-c", Source: "backlog", ID: "task-12", Bucket: 1},
		{Key: "gh-1", Source: "github", ID: "1", Bucket: 1, CreatedAt: d(5)},
		{Key: "gh-2", Source: "github", ID: "2", Bucket: 1, CreatedAt: d(2)},
		{Key: "ticket-3", Source: "hive", ID: "T-3", Bucket: 0},
		{Key: "bl-o2", Source: "backlog", ID: "BACK-10", Bucket: 2, Ordinal: f64(2)},
		{Key: "bl-o1", Source: "backlog", ID: "BACK-9", Bucket: 2, Ordinal: f64(1)},
		{Key: "bl-un", Source: "backlog", ID: "BACK-1", Bucket: 2},
		{Key: "x-1", Source: "other", ID: "weird", Bucket: 2},
		{Key: "bl-nt", Source: "backlog", ID: "notail", Bucket: BucketNone},
	}
}

func keysOf(cs []Candidate) []string {
	var k []string
	for _, c := range cs {
		k = append(k, c.Key)
	}
	return k
}

func TestQ2Order(t *testing.T) {
	cases := []struct {
		sources []string
		want    []string
	}{
		{[]string{"backlog", "github", "hive"}, []string{
			"ticket-3", "bl-b", "bl-a", "bl-c", "gh-2", "gh-1",
			"bl-o1", "bl-o2", "bl-un", "x-1", "bl-nt"}},
		{[]string{"hive", "github", "backlog"}, []string{
			"ticket-3", "gh-2", "gh-1", "bl-b", "bl-a", "bl-c",
			"bl-o1", "bl-o2", "bl-un", "x-1", "bl-nt"}},
	}
	for _, c := range cases {
		for seed := int64(1); seed <= 3; seed++ {
			cs := qTable()
			rand.New(rand.NewSource(seed)).Shuffle(len(cs), func(i, j int) { cs[i], cs[j] = cs[j], cs[i] })
			SortCandidates(cs, c.sources)
			if got := keysOf(cs); !reflect.DeepEqual(got, c.want) {
				t.Errorf("sources %v seed %d:\n got %v\nwant %v", c.sources, seed, got, c.want)
			}
		}
	}
}

// TestQ2NumericTail is the Q2 row for ids that are all digits.
func TestQ2NumericTail(t *testing.T) {
	rows := []struct {
		a, b string
		want int
	}{
		{"9", "10", -1},
		{"10", "9", 1},
		{"009", "9", -1}, // equal tails fall back to byte order, as for "a-009" and "a-9"
		{"9", "009", 1},
		{"9", "9", 0},
		{"", "1a", -1}, // neither has a tail: byte order
		{"1a", "", 1},
		{"1a", "2a", -1},
		{"9", "1a", -1}, // a numeric tail sorts before none
		{"a-9", "a-10", -1},
		{"a-009", "a-9", -1},
	}
	for _, r := range rows {
		if got := CompareIDs(r.a, r.b); got != r.want {
			t.Errorf("CompareIDs(%q, %q) = %d, want %d", r.a, r.b, got, r.want)
		}
	}
}

func TestCompareIDs(t *testing.T) {
	order := []string{"task-4.2", "task-4.10", "task-12", "BACK-9", "BACK-10", "alpha"}
	// task-12 and BACK-9 compare by tail: 9 before 12.
	want := []string{"task-4.2", "task-4.10", "BACK-9", "BACK-10", "task-12", "alpha"}
	cs := make([]Candidate, len(order))
	for i, id := range order {
		cs[i] = Candidate{Key: id, ID: id}
	}
	SortCandidates(cs, nil)
	if got := keysOf(cs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if CompareIDs("a-4", "a-4.1") >= 0 || CompareIDs("a-04", "a-4") == 0 || CompareIDs("x", "x") != 0 {
		t.Fatal("tail edge cases")
	}
	if CompareIDs("a-99999999999999999999999", "a-100000000000000000000000") >= 0 {
		t.Fatal("long numbers must compare numerically without overflow")
	}
}

func TestQ3TotalOrder(t *testing.T) {
	cs := qTable()
	for _, srcs := range [][]string{{"backlog", "github", "hive"}, {"hive"}, nil} {
		for _, a := range cs {
			if CompareCandidates(a, a, srcs) != 0 {
				t.Fatalf("Compare(a,a) != 0 for %s", a.Key)
			}
			for _, b := range cs {
				if CompareCandidates(a, b, srcs) != -CompareCandidates(b, a, srcs) {
					t.Fatalf("not antisymmetric: %s %s", a.Key, b.Key)
				}
			}
		}
	}
}
