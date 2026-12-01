// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	pullPages    = 5
	pullPageSize = 100
	// pullBodyMax is the longest PR body kept; the rest is cut.
	pullBodyMax = 4096
)

// PullSummary is a merged pull request as the sweep reads it. Body is cut to
// 4096 bytes.
type PullSummary struct {
	Number   int
	Author   string
	MergedAt time.Time
	Body     string
}

// PullList is the merged pull requests of a window. Truncated is true when the
// page limit cut the read short.
type PullList struct {
	Pulls     []PullSummary
	Truncated bool
}

// PullLister is implemented by a forge that can list merged pull requests.
// Only the github forge does.
type PullLister interface {
	MergedSince(ctx context.Context, since time.Time) (PullList, error)
}

// listedPull is the part of a closed pull request object read here.
type listedPull struct {
	Number    int        `json:"number"`
	MergedAt  *time.Time `json:"merged_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	Body      string     `json:"body"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

// MergedSince lists the pull requests merged at or after since, newest update
// first, from at most five pages of the closed list. It stops at the first page
// whose last item was last updated before since.
func (g *github) MergedSince(ctx context.Context, since time.Time) (PullList, error) {
	var list PullList
	for page := 1; page <= pullPages; page++ {
		var prs []listedPull
		q := fmt.Sprintf("?state=closed&sort=updated&direction=desc&per_page=%d&page=%d", pullPageSize, page)
		if _, err := g.t.do(ctx, "GET", g.repoAPI+"/pulls"+q, nil, &prs); err != nil {
			return PullList{}, fmt.Errorf("forge: merged pull requests: %w", err)
		}
		for _, p := range prs {
			if p.MergedAt == nil || p.MergedAt.Before(since) {
				continue
			}
			list.Pulls = append(list.Pulls, PullSummary{Number: p.Number, Author: p.User.Login,
				MergedAt: p.MergedAt.UTC(), Body: cutBody(p.Body)})
		}
		if len(prs) < pullPageSize || prs[len(prs)-1].UpdatedAt.Before(since) {
			return list, nil
		}
	}
	list.Truncated = true
	return list, nil
}

// cutBody keeps at most pullBodyMax bytes, without a split character.
func cutBody(s string) string {
	if len(s) <= pullBodyMax {
		return s
	}
	s = s[:pullBodyMax]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// NewTokenPullLister returns a PullLister for repository ("owner/repo") that
// talks to apiBase with token and never runs gh.
func NewTokenPullLister(repository, token, apiBase string) (PullLister, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || !ownerPattern.MatchString(owner) || !repoPattern.MatchString(repo) {
		return nil, fmt.Errorf("forge: repository must be owner/repo: %w", ErrForgeRemote)
	}
	if token == "" {
		return nil, fmt.Errorf("forge: no token: %w", ErrNoForgeAuth)
	}
	return &github{t: &tokenTransport{base: apiBase, token: token, client: tokenClient()},
		owner: owner, repo: repo, repoAPI: "/repos/" + owner + "/" + repo}, nil
}
