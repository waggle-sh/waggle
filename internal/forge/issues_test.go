// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const issuesPath = "/repos/o/r/issues?state=open&sort=created&direction=asc&per_page=100&page=1"

// issueServer answers every list request with fn(per_page, page) and records
// the request paths.
func issueServer(t *testing.T, fn func(per, page int) (int, string)) (IssueLister, *[]string, *httptest.Server) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.RequestURI())
		mu.Unlock()
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		status, body := fn(per, page)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	l, err := NewTokenIssueLister("o/r", "tok-secret", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return l, &paths, srv
}

// items builds n issue objects numbered from first; every pr-th is a pull request.
func items(first, n int, pr map[int]bool) string {
	var parts []string
	for i := first; i < first+n; i++ {
		extra := ""
		if pr[i] {
			extra = `,"pull_request":{}`
		}
		parts = append(parts, fmt.Sprintf(`{"number":%d,"title":"t%d","body":"b","created_at":"2026-01-01T00:00:00Z","labels":[{"name":"x"}],"assignees":[{"login":"u"}]%s}`, i, i, extra))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestOpenIssuesPages(t *testing.T) { // L1
	l, paths, _ := issueServer(t, func(per, page int) (int, string) {
		if page == 1 {
			return 200, items(1, 100, map[int]bool{5: true, 6: true})
		}
		return 200, items(101, 40, map[int]bool{120: true})
	})
	got, err := l.OpenIssues(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Issues) != 137 || got.Truncated || got.Issues[0].Number != 1 || got.Issues[136].Number != 140 {
		t.Errorf("issues %d truncated %v", len(got.Issues), got.Truncated)
	}
	if is := got.Issues[0]; is.Title != "t1" || is.Body != "b" || is.Labels[0] != "x" || is.Assignees[0] != "u" || is.CreatedAt.IsZero() {
		t.Errorf("fields %+v", is)
	}
	if (*paths)[0] != issuesPath || len(*paths) != 2 {
		t.Errorf("requests %v", *paths)
	}

	l, paths, _ = issueServer(t, func(per, page int) (int, string) { return 200, items((page-1)*100+1, 100, nil) })
	got, err = l.OpenIssues(context.Background())
	if err != nil || !got.Truncated || len(got.Issues) != 1000 || len(*paths) != 10 {
		t.Errorf("full pages: err %v truncated %v issues %d requests %d", err, got.Truncated, len(got.Issues), len(*paths))
	}
}

func TestOpenIssuesBodyCap(t *testing.T) { // L2
	big := `[{"number":1,"title":"` + strings.Repeat("x", maxBody) + `"}]`
	l, paths, _ := issueServer(t, func(per, page int) (int, string) {
		if per > 5 {
			return 200, big
		}
		return 200, items(1, 3, nil)
	})
	got, err := l.OpenIssues(context.Background())
	if err != nil || len(got.Issues) != 3 {
		t.Fatalf("err %v issues %d", err, len(got.Issues))
	}
	want := []string{issuesPath, "/repos/o/r/issues?state=open&sort=created&direction=asc&per_page=25&page=1",
		"/repos/o/r/issues?state=open&sort=created&direction=asc&per_page=5&page=1"}
	if fmt.Sprint(*paths) != fmt.Sprint(want) {
		t.Errorf("requests %v", *paths)
	}

	l, _, _ = issueServer(t, func(int, int) (int, string) { return 200, big })
	if _, err = l.OpenIssues(context.Background()); err == nil || strings.Contains(err.Error(), "xxx") {
		t.Errorf("too large error %v", err)
	}
}

func TestOpenIssuesPageCapAfterStepDown(t *testing.T) { // L2 variant
	big := `[{"number":1,"title":"` + strings.Repeat("x", maxBody) + `"}]`
	l, paths, _ := issueServer(t, func(per, page int) (int, string) {
		if per == 100 {
			return 200, big
		}
		return 200, items((page-1)*per+1, per, nil)
	})
	got, err := l.OpenIssues(context.Background())
	if err != nil || !got.Truncated || len(got.Issues) != 250 {
		t.Fatalf("err %v truncated %v issues %d", err, got.Truncated, len(got.Issues))
	}
	if len(*paths) != 11 || (*paths)[0] != issuesPath {
		t.Fatalf("requests %d: %v", len(*paths), *paths)
	}
	for i, p := range (*paths)[1:] {
		want := "/repos/o/r/issues?state=open&sort=created&direction=asc&per_page=25&page=" + strconv.Itoa(i+1)
		if p != want {
			t.Errorf("request %d is %s, want %s", i+1, p, want)
		}
	}
}

func TestOpenIssuesPageNumberAfterStepDown(t *testing.T) {
	big := `[{"number":1,"title":"` + strings.Repeat("x", maxBody) + `"}]`
	l, paths, _ := issueServer(t, func(per, page int) (int, string) {
		switch {
		case per == 100 && page == 1:
			return 200, items(1, 100, nil)
		case per == 100:
			return 200, big
		}
		return 200, items(101, 2, nil)
	})
	got, err := l.OpenIssues(context.Background())
	if err != nil || len(got.Issues) != 102 {
		t.Fatalf("err %v issues %d", err, len(got.Issues))
	}
	if last := (*paths)[len(*paths)-1]; !strings.HasSuffix(last, "per_page=25&page=5") {
		t.Errorf("same issues not asked for: %v", *paths)
	}
}

func TestOpenIssuesErrors(t *testing.T) { // L3
	for _, st := range []int{401, 403, 404, 500} {
		l, _, _ := issueServer(t, func(int, int) (int, string) { return st, `{"message":"leak tok-secret text"}` })
		_, err := l.OpenIssues(context.Background())
		var se *StatusError
		if !errors.As(err, &se) || se.Status != st || strings.Contains(err.Error(), "leak") || strings.Contains(err.Error(), "tok-secret") {
			t.Errorf("status %d: %v", st, err)
		}
	}
	body := `[{"number":1,"body":null,"title":"a"},{"number":0},{"number":"7"},{"number":-3},{"number":2,"labels":null,"assignees":null,"pull_request":null},42,{"number":3,"body":"` +
		strings.Repeat("é", 40000) + `"}]`
	l, _, _ := issueServer(t, func(int, int) (int, string) { return 200, body })
	got, err := l.OpenIssues(context.Background())
	if err != nil || len(got.Issues) != 3 {
		t.Fatalf("err %v issues %+v", err, got.Issues)
	}
	if got.Issues[0].Body != "" || got.Issues[1].Labels != nil || got.Issues[1].Number != 2 {
		t.Errorf("shapes %+v", got.Issues[:2])
	}
	if b := got.Issues[2].Body; len(b) != 65536 || strings.ContainsRune(b, '�') {
		t.Errorf("body cut to %d", len(b))
	}
	l, _, _ = issueServer(t, func(int, int) (int, string) { return 200, `{"not":"a list"}` })
	if _, err := l.OpenIssues(context.Background()); err == nil || strings.Contains(err.Error(), "tok-secret") {
		t.Errorf("object body: %v", err)
	}
}

func TestNewTokenIssueLister(t *testing.T) { // L4
	if _, err := NewTokenIssueLister("o/r", "", "http://x"); !errors.Is(err, ErrNoForgeAuth) {
		t.Errorf("empty token: %v", err)
	}
	for _, repo := range []string{"a/../b", "a", "a/b/c", "o/.."} {
		if _, err := NewTokenIssueLister(repo, "t", "http://x"); !errors.Is(err, ErrForgeRemote) {
			t.Errorf("%s: %v", repo, err)
		}
	}
	var f any = &github{}
	if _, ok := f.(IssueLister); !ok {
		t.Error("github does not list issues")
	}
	if _, ok := any(&none{}).(IssueLister); ok {
		t.Error("none lists issues")
	}
}
