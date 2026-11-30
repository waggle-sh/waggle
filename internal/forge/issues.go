// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Bounds of one issue list: 100 issues a page at most, 10 full pages at most,
// and a body kept to 64 KiB.
const (
	issuePageSize  = 100
	issueMaxPages  = 10
	issueBodyBytes = 65536
)

// issuePageSizes is the page size ladder. A page over the response cap moves
// one step down and the same issues are asked for again.
var issuePageSizes = [...]int{100, 25, 5, 1}

// Issue is one open issue. A pull request is dropped before this type is
// built. Body is cut at 64 KiB. Labels and Assignees are names only.
type Issue struct {
	Number            int
	Title, Body       string
	Labels, Assignees []string
	CreatedAt         time.Time
}

// IssueList is the open issues, oldest first. Truncated is true when the page
// cap was reached with a full last page.
type IssueList struct {
	Issues    []Issue
	Truncated bool
}

// IssueLister is implemented by a forge that can list open issues. Only the
// github forge does.
type IssueLister interface {
	OpenIssues(ctx context.Context) (IssueList, error)
}

// rawIssue is the part of an issue object read here. A missing or null field
// reads as empty; a number that is not an integer fails the item.
type rawIssue struct {
	Number      int     `json:"number"`
	Title       string  `json:"title"`
	Body        *string `json:"body"`
	CreatedAt   string  `json:"created_at"`
	PullRequest *struct {
	} `json:"pull_request"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
}

// OpenIssues lists the open issues, oldest first, a page at a time until a
// short page or the page cap. A response over the body cap steps the page size
// down and asks again for the same issues. Errors carry a status at most.
func (g *github) OpenIssues(ctx context.Context) (IssueList, error) {
	var out IssueList
	step, consumed := 0, 0
	// pages counts pages that returned; a retry after an oversize page does not.
	for pages := 0; pages < issueMaxPages; {
		per := issuePageSizes[step]
		// consumed is a multiple of every size, so the page is whole.
		path := g.repoAPI + "/issues?state=open&sort=created&direction=asc&per_page=" +
			strconv.Itoa(per) + "&page=" + strconv.Itoa(consumed/per+1)
		var items []json.RawMessage
		if _, err := g.t.do(ctx, "GET", path, nil, &items); err != nil {
			if errors.Is(err, errBodyTooLarge) {
				if step++; step < len(issuePageSizes) {
					continue
				}
				return IssueList{}, errors.New("forge: issues: a page is over the response size cap")
			}
			var ae *apiError
			if errors.As(err, &ae) {
				return IssueList{}, &StatusError{Status: ae.Status}
			}
			if cerr := ctx.Err(); cerr != nil {
				return IssueList{}, cerr
			}
			return IssueList{}, errors.New("forge: issues: the request failed")
		}
		for _, raw := range items {
			if is, ok := parseIssue(raw); ok {
				out.Issues = append(out.Issues, is)
			}
		}
		consumed += len(items)
		pages++
		if len(items) < per {
			return out, nil
		}
		// Step back up to the largest size the offset is a multiple of, so one
		// oversize issue does not hold the rest of the read at a small size.
		for step = 0; consumed%issuePageSizes[step] != 0; step++ {
		}
	}
	out.Truncated = true
	return out, nil
}

// parseIssue reads one item; ok is false for a pull request or an item with no
// usable number.
func parseIssue(raw json.RawMessage) (Issue, bool) {
	var r rawIssue
	if err := json.Unmarshal(raw, &r); err != nil || r.PullRequest != nil || r.Number <= 0 {
		return Issue{}, false
	}
	is := Issue{Number: r.Number, Title: r.Title}
	if r.Body != nil {
		is.Body = cutUTF8(*r.Body, issueBodyBytes)
	}
	is.CreatedAt, _ = time.Parse(time.RFC3339, r.CreatedAt)
	for _, l := range r.Labels {
		if l.Name != "" {
			is.Labels = append(is.Labels, l.Name)
		}
	}
	for _, a := range r.Assignees {
		if a.Login != "" {
			is.Assignees = append(is.Assignees, a.Login)
		}
	}
	return is, true
}

// cutUTF8 cuts s at max bytes without splitting a rune.
func cutUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// NewTokenIssueLister returns an IssueLister for repository ("owner/repo")
// that talks to apiBase with token and never runs gh. It exists for callers
// that must point the read at another API host, such as a test server.
func NewTokenIssueLister(repository, token, apiBase string) (IssueLister, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || !ownerPattern.MatchString(owner) || !repoPattern.MatchString(repo) || repo == "." || repo == ".." {
		return nil, fmt.Errorf("forge: repository must be owner/repo: %w", ErrForgeRemote)
	}
	if token == "" {
		return nil, fmt.Errorf("forge: no token: %w", ErrNoForgeAuth)
	}
	return &github{t: &tokenTransport{base: apiBase, token: token, client: tokenClient()},
		owner: owner, repo: repo, repoAPI: "/repos/" + owner + "/" + repo}, nil
}
