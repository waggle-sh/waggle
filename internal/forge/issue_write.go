// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// IssueComment is one issue comment. Author is the login only and Body is cut
// at maxIssueText bytes. It is an alias of an unnamed struct so that a caller
// that may not import this package (internal/claims/mirror) can name the same
// type and have IssueWriter satisfy its own interface with no adapter.
type IssueComment = struct {
	ID           int64
	Author, Body string
}

// IssueInfo is one issue. Pull requests are refused with ErrUnsupported. Body
// is cut at maxIssueText bytes. It is an alias for the reason IssueComment is.
type IssueInfo = struct {
	Number              int
	Open                bool
	Author, Title, Body string
	Labels, Assignees   []string
}

// IssueWriter is the issue write the claims mirror needs. The github forge
// implements it and the none forge does not; find it with a type assertion, as
// PRFinder is found. Errors name the operation and carry the HTTP status only.
type IssueWriter interface {
	Login(ctx context.Context) (string, error)
	ListIssueComments(ctx context.Context, n int) ([]IssueComment, bool, error)
	CreateIssueComment(ctx context.Context, n int, body string) (int64, error)
	EditIssueComment(ctx context.Context, id int64, body string) error
	DeleteIssueComment(ctx context.Context, id int64) error
	AddIssueLabel(ctx context.Context, n int, label string) error
	RemoveIssueLabel(ctx context.Context, n int, label string) error
	AddAssignee(ctx context.Context, n int, login string) (assigned bool, err error)
	RemoveAssignee(ctx context.Context, n int, login string) error
	GetIssue(ctx context.Context, n int) (IssueInfo, error)
	FindIssue(ctx context.Context, label, marker, author string) (IssueInfo, bool, error)
	CreateIssue(ctx context.Context, title, body string, labels []string) (IssueInfo, error)
	EditIssue(ctx context.Context, n int, e IssueEdit) error
}

// IssueEdit is the change EditIssue makes: a nil field is left alone. It is an
// alias for the reason IssueComment is.
type IssueEdit = struct{ Title, Body, State *string }

var _ IssueWriter = (*github)(nil)

const (
	maxIssueText   = 65536
	writePageSize  = 100
	writeMaxPages  = 10
	issueListQuery = "?per_page=100&page="
)

// NewTokenIssueWriter returns an IssueWriter for repository ("owner/repo") that
// talks to apiBase with token and never runs gh. Tests use it.
func NewTokenIssueWriter(repository, token, apiBase string) (IssueWriter, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || !ownerPattern.MatchString(owner) || !repoPattern.MatchString(repo) || repo == "." || repo == ".." {
		return nil, fmt.Errorf("forge: issues: repository must be owner/repo: %w", ErrForgeRemote)
	}
	if token == "" {
		return nil, fmt.Errorf("forge: issues: no token: %w", ErrNoForgeAuth)
	}
	return &github{t: &tokenTransport{base: apiBase, token: token, client: tokenClient()},
		owner: owner, repo: repo, repoAPI: "/repos/" + owner + "/" + repo}, nil
}

// issueCall is one REST call. A non-2xx answer becomes a *StatusError and any
// other failure a plain error naming op: neither holds GitHub's text, a header,
// a request body or the token. A status in ok is success.
func (g *github) issueCall(ctx context.Context, op, method, path string, in, out any, ok ...int) error {
	_, err := g.t.do(ctx, method, path, in, out)
	var ae *apiError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		for _, s := range ok {
			if ae.Status == s {
				return nil
			}
		}
		return fmt.Errorf("forge: %s: %w", op, &StatusError{Status: ae.Status})
	case errors.Is(err, errBodyTooLarge):
		return fmt.Errorf("forge: %s: %w", op, errBodyTooLarge)
	case ctx.Err() != nil:
		return fmt.Errorf("forge: %s: %w", op, ctx.Err())
	}
	return fmt.Errorf("forge: %s: the request failed", op)
}

func issueText(s string) string {
	if len(s) > maxIssueText {
		s = s[:maxIssueText]
	}
	return strings.ToValidUTF8(s, "")
}

func checkIssue(n int) error {
	if n <= 0 {
		return errors.New("forge: issue number must be positive")
	}
	return nil
}

// Login is the authenticated login (GET /user).
func (g *github) Login(ctx context.Context) (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	if err := g.issueCall(ctx, "read the login", "GET", "/user", nil, &u); err != nil {
		return "", err
	}
	if u.Login == "" {
		return "", errors.New("forge: read the login: GitHub sent none")
	}
	return u.Login, nil
}

type issueCommentJSON struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// ListIssueComments lists the comments of issue n, oldest first, at most
// writeMaxPages pages; capped is true when the page cap cut the list.
func (g *github) ListIssueComments(ctx context.Context, n int) ([]IssueComment, bool, error) {
	if err := checkIssue(n); err != nil {
		return nil, false, err
	}
	var all []IssueComment
	for page := 1; page <= writeMaxPages; page++ {
		var cs []issueCommentJSON
		path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/comments" + issueListQuery + strconv.Itoa(page)
		if err := g.issueCall(ctx, "list comments of issue "+strconv.Itoa(n), "GET", path, nil, &cs); err != nil {
			return nil, false, err
		}
		for _, c := range cs {
			all = append(all, IssueComment{ID: c.ID, Author: c.User.Login, Body: issueText(c.Body)})
		}
		if len(cs) < writePageSize {
			return all, false, nil
		}
	}
	return all, true, nil
}

// CreateIssueComment posts a comment on issue n and returns its id.
func (g *github) CreateIssueComment(ctx context.Context, n int, body string) (int64, error) {
	if err := checkIssue(n); err != nil {
		return 0, err
	}
	var c issueCommentJSON
	path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/comments"
	if err := g.issueCall(ctx, "create a comment on issue "+strconv.Itoa(n), "POST", path, map[string]string{"body": body}, &c); err != nil {
		return 0, err
	}
	return c.ID, nil
}

// EditIssueComment replaces the body of comment id.
func (g *github) EditIssueComment(ctx context.Context, id int64, body string) error {
	path := g.repoAPI + "/issues/comments/" + strconv.FormatInt(id, 10)
	return g.issueCall(ctx, "edit a comment", "PATCH", path, map[string]string{"body": body}, nil)
}

// DeleteIssueComment deletes comment id. A missing comment is success.
func (g *github) DeleteIssueComment(ctx context.Context, id int64) error {
	path := g.repoAPI + "/issues/comments/" + strconv.FormatInt(id, 10)
	return g.issueCall(ctx, "delete a comment", "DELETE", path, nil, nil, 404)
}

// AddIssueLabel adds label to issue n; GitHub creates a missing label.
func (g *github) AddIssueLabel(ctx context.Context, n int, label string) error {
	if err := checkIssue(n); err != nil {
		return err
	}
	path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/labels"
	return g.issueCall(ctx, "add a label to issue "+strconv.Itoa(n), "POST", path, map[string][]string{"labels": {label}}, nil)
}

// RemoveIssueLabel removes label from issue n. A label that is not there is
// success.
func (g *github) RemoveIssueLabel(ctx context.Context, n int, label string) error {
	if err := checkIssue(n); err != nil {
		return err
	}
	path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/labels/" + url.PathEscape(label)
	return g.issueCall(ctx, "remove a label from issue "+strconv.Itoa(n), "DELETE", path, nil, nil, 404)
}

type assigneesJSON struct {
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
}

func (a assigneesJSON) logins() []string {
	out := []string{}
	for _, x := range a.Assignees {
		out = append(out, x.Login)
	}
	return out
}

// AddAssignee assigns login to issue n. GitHub answers 201 and silently drops a
// login it cannot assign, so assigned is true only when the answer lists login
// (A to Z folded).
func (g *github) AddAssignee(ctx context.Context, n int, login string) (bool, error) {
	if err := checkIssue(n); err != nil {
		return false, err
	}
	var a assigneesJSON
	path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/assignees"
	if err := g.issueCall(ctx, "assign issue "+strconv.Itoa(n), "POST", path, map[string][]string{"assignees": {login}}, &a); err != nil {
		return false, err
	}
	for _, l := range a.logins() {
		if strings.EqualFold(l, login) {
			return true, nil
		}
	}
	return false, nil
}

// RemoveAssignee removes login from the assignees of issue n.
func (g *github) RemoveAssignee(ctx context.Context, n int, login string) error {
	if err := checkIssue(n); err != nil {
		return err
	}
	path := g.repoAPI + "/issues/" + strconv.Itoa(n) + "/assignees"
	return g.issueCall(ctx, "unassign issue "+strconv.Itoa(n), "DELETE", path, map[string][]string{"assignees": {login}}, nil)
}

type issueJSON struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct{} `json:"pull_request"`
	assigneesJSON
}

func (j issueJSON) info() IssueInfo {
	in := IssueInfo{Number: j.Number, Open: j.State == "open", Author: j.User.Login, Title: issueText(j.Title),
		Body: issueText(j.Body), Labels: []string{}, Assignees: j.logins()}
	for _, l := range j.Labels {
		in.Labels = append(in.Labels, l.Name)
	}
	return in
}

// GetIssue reads issue n. A pull request is ErrUnsupported.
func (g *github) GetIssue(ctx context.Context, n int) (IssueInfo, error) {
	if err := checkIssue(n); err != nil {
		return IssueInfo{}, err
	}
	var j issueJSON
	if err := g.issueCall(ctx, "read issue "+strconv.Itoa(n), "GET", g.repoAPI+"/issues/"+strconv.Itoa(n), nil, &j); err != nil {
		return IssueInfo{}, err
	}
	if j.PullRequest != nil {
		return IssueInfo{}, fmt.Errorf("forge: read issue %d: it is a pull request: %w", n, ErrUnsupported)
	}
	return j.info(), nil
}

// FindIssue returns the first issue by author with label whose body has a line
// that starts with marker, over at most writeMaxPages pages. An issue by anyone
// else is skipped and the search goes on. Pull requests never match.
func (g *github) FindIssue(ctx context.Context, label, marker, author string) (IssueInfo, bool, error) {
	if marker == "" {
		return IssueInfo{}, false, errors.New("forge: find an issue: empty marker")
	}
	for page := 1; page <= writeMaxPages; page++ {
		var js []issueJSON
		path := g.repoAPI + "/issues?labels=" + url.QueryEscape(label) + "&state=all&per_page=100&page=" + strconv.Itoa(page)
		if err := g.issueCall(ctx, "find an issue", "GET", path, nil, &js); err != nil {
			return IssueInfo{}, false, err
		}
		for _, j := range js {
			if j.PullRequest != nil || !strings.EqualFold(j.User.Login, author) {
				continue
			}
			for _, line := range strings.Split(j.Body, "\n") {
				if strings.HasPrefix(strings.TrimSuffix(line, "\r"), marker) {
					return j.info(), true, nil
				}
			}
		}
		if len(js) < writePageSize {
			break
		}
	}
	return IssueInfo{}, false, nil
}

// CreateIssue opens an issue with title, body and labels.
func (g *github) CreateIssue(ctx context.Context, title, body string, labels []string) (IssueInfo, error) {
	var j issueJSON
	in := map[string]any{"title": title, "body": body, "labels": labels}
	if err := g.issueCall(ctx, "create an issue", "POST", g.repoAPI+"/issues", in, &j); err != nil {
		return IssueInfo{}, err
	}
	return j.info(), nil
}

// EditIssue changes the title, body or state of issue n; a nil field is left
// alone.
func (g *github) EditIssue(ctx context.Context, n int, e IssueEdit) error {
	if err := checkIssue(n); err != nil {
		return err
	}
	in := map[string]string{}
	for k, v := range map[string]*string{"title": e.Title, "body": e.Body, "state": e.State} {
		if v != nil {
			in[k] = *v
		}
	}
	return g.issueCall(ctx, "edit issue "+strconv.Itoa(n), "PATCH", g.repoAPI+"/issues/"+strconv.Itoa(n), in, nil)
}
