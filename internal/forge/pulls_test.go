// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var pullSince = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// pullNode renders one closed pull request; merged false leaves merged_at null.
func pullNode(n int, merged bool, mergedAt, updatedAt time.Time, body string) string {
	m := "null"
	if merged {
		m = fmt.Sprintf("%q", mergedAt.Format(time.RFC3339))
	}
	return fmt.Sprintf(`{"number":%d,"merged_at":%s,"updated_at":%q,"body":%q,"user":{"login":"alice"}}`,
		n, m, updatedAt.Format(time.RFC3339), body)
}

// pullServer answers each page with the given JSON array and records the
// request URIs.
func pullServer(t *testing.T, pages ...string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		n := len(seen)
		mu.Unlock()
		if n > len(pages) {
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, pages[n-1])
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func pageOf(nodes ...string) string { return "[" + strings.Join(nodes, ",") + "]" }

func listerFor(t *testing.T, srv *httptest.Server) PullLister {
	t.Helper()
	l, err := NewTokenPullLister("o/r", "tok", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// M4: pages of 100 and 40 give the merged ones among them in order, and the
// first request is exactly the documented path.
func TestMergedSincePages(t *testing.T) {
	fresh := pullSince.Add(time.Hour)
	var p1, p2 []string
	for i := 1; i <= 100; i++ {
		p1 = append(p1, pullNode(i, i%2 == 0, fresh, fresh, ""))
	}
	for i := 101; i <= 140; i++ {
		p2 = append(p2, pullNode(i, true, fresh, fresh, ""))
	}
	srv, seen := pullServer(t, pageOf(p1...), pageOf(p2...))
	got, err := listerFor(t, srv).MergedSince(context.Background(), pullSince)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pulls) != 50+40 || got.Truncated {
		t.Fatalf("got %d pulls, truncated %v", len(got.Pulls), got.Truncated)
	}
	if got.Pulls[0].Number != 2 || got.Pulls[49].Number != 100 || got.Pulls[50].Number != 101 || got.Pulls[0].Author != "alice" {
		t.Errorf("order or author wrong: %+v %+v %+v", got.Pulls[0], got.Pulls[49], got.Pulls[50])
	}
	want := "/repos/o/r/pulls?state=closed&sort=updated&direction=desc&per_page=100&page=1"
	if len(*seen) != 2 || (*seen)[0] != want {
		t.Errorf("requests = %q", *seen)
	}
}

// Paging stops at a page that ends before since, and a PR merged before since
// is left out.
func TestMergedSinceStopsAtOldPage(t *testing.T) {
	fresh, old := pullSince.Add(time.Hour), pullSince.Add(-time.Hour)
	var p1 []string
	for i := 1; i <= 99; i++ {
		p1 = append(p1, pullNode(i, true, fresh, fresh, ""))
	}
	p1 = append(p1, pullNode(100, true, old, old, ""))
	srv, seen := pullServer(t, pageOf(p1...), pageOf(pullNode(200, true, fresh, fresh, "")))
	got, err := listerFor(t, srv).MergedSince(context.Background(), pullSince)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pulls) != 99 || got.Truncated || len(*seen) != 1 {
		t.Errorf("pulls %d truncated %v requests %d", len(got.Pulls), got.Truncated, len(*seen))
	}
}

// Five full pages give Truncated and no sixth request; the body is cut.
func TestMergedSinceTruncatedAndBodyCut(t *testing.T) {
	fresh := pullSince.Add(time.Hour)
	long := strings.Repeat("a", 5000)
	var page []string
	for i := 1; i <= 100; i++ {
		page = append(page, pullNode(i, true, fresh, fresh, long))
	}
	p := pageOf(page...)
	srv, seen := pullServer(t, p, p, p, p, p, p)
	got, err := listerFor(t, srv).MergedSince(context.Background(), pullSince)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || len(*seen) != 5 || len(got.Pulls) != 500 {
		t.Fatalf("truncated %v requests %d pulls %d", got.Truncated, len(*seen), len(got.Pulls))
	}
	if len(got.Pulls[0].Body) != 4096 {
		t.Errorf("body length %d", len(got.Pulls[0].Body))
	}
}

func TestMergedSinceFailure(t *testing.T) {
	srv, _ := pullServer(t)
	if _, err := listerFor(t, srv).MergedSince(context.Background(), pullSince); err == nil || strings.Contains(err.Error(), "tok") {
		t.Errorf("err = %v; want an error without the token", err)
	}
}

func TestNewTokenPullListerRefusals(t *testing.T) {
	if _, err := NewTokenPullLister("o/r", "", "http://x"); !errors.Is(err, ErrNoForgeAuth) {
		t.Errorf("empty token: %v", err)
	}
	if _, err := NewTokenPullLister("a/../b", "tok", "http://x"); !errors.Is(err, ErrForgeRemote) {
		t.Errorf("bad repository: %v", err)
	}
}
