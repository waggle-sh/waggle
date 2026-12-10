// SPDX-License-Identifier: Apache-2.0

package forge

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// LabelEnsurer creates a repository label if it is missing. The github forge
// implements it and the none forge does not; find it with a type assertion, as
// IssueWriter is found. It is separate from IssueWriter so no existing fake
// changes. Errors name the operation and carry the HTTP status only.
type LabelEnsurer interface {
	// Repository is "owner/repo", the repository EnsureLabel writes to.
	Repository() string
	// EnsureLabel creates the label when it is absent. An existing label is
	// not touched: created is false and so is err.
	EnsureLabel(ctx context.Context, name, color, description string) (created bool, err error)
}

var _ LabelEnsurer = (*github)(nil)

// NewTokenLabelEnsurer returns a LabelEnsurer for repository ("owner/repo")
// that talks to apiBase with token and never runs gh. Tests use it.
func NewTokenLabelEnsurer(repository, token, apiBase string) (LabelEnsurer, error) {
	w, err := NewTokenIssueWriter(repository, token, apiBase)
	if err != nil {
		return nil, err
	}
	return w.(*github), nil
}

// Repository is "owner/repo" of the remote.
func (g *github) Repository() string { return g.owner + "/" + g.repo }

// EnsureLabel reads the label and creates it only on a 404. A 422 on the
// create means the label appeared in between, or differs only in case: it
// exists.
func (g *github) EnsureLabel(ctx context.Context, name, color, description string) (bool, error) {
	if name == "" {
		return false, errors.New("forge: ensure a label: name is empty")
	}
	err := g.issueCall(ctx, "read label "+name, "GET", g.repoAPI+"/labels/"+url.PathEscape(name), nil, nil)
	if err == nil {
		return false, nil
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 404 {
		return false, err
	}
	in := map[string]string{"name": name, "color": strings.TrimPrefix(color, "#"), "description": description}
	err = g.issueCall(ctx, "create label "+name, "POST", g.repoAPI+"/labels", in, nil)
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &se) && se.Status == 422:
		return false, nil
	}
	return false, err
}
