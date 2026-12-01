// SPDX-License-Identifier: Apache-2.0

package claims

import (
	"errors"
	"slices"
	"strings"
)

// DefaultSteeringPaths are the steering files an absent steering_paths takes
// (Q-T141-6). The config file is added to every list by NewGovernance.
var DefaultSteeringPaths = []string{"VISION.md", "ROADMAP.md"}

// GovernanceSpec is the parsed governance block as plain values. Nil means
// the key was absent; a non-nil empty value fails closed in NewGovernance.
// internal/config builds it with GovernanceConfig.Spec.
type GovernanceSpec struct {
	Owners         []string
	Reprioritizers map[string][]string // area name to logins
	Areas          map[string]string   // area name to "label:<name>" or "path:<prefix>"
	SteeringPaths  []string
}

// Governance answers who owns, who may reprioritize and which paths steer.
// It is pure: it reads nothing and enforces nothing.
type Governance struct {
	owners     []string // folded, sorted
	leads      map[string][]string
	areas      map[string]string // folded
	steering   []string          // folded
	configFile string
}

// NewGovernance resolves spec. An absent Owners takes admins; no owners at all
// is an error. An absent SteeringPaths takes DefaultSteeringPaths, and
// configFile is always steering.
func NewGovernance(spec GovernanceSpec, admins []string, configFile string) (*Governance, error) {
	if configFile == "" {
		return nil, errors.New("claims: governance: config file is required")
	}
	owners := spec.Owners
	if owners == nil {
		owners = admins
	}
	list := "owners"
	if spec.Owners == nil {
		list = "admins"
	}
	if hasBlank(owners) {
		return nil, errors.New("claims: governance: empty login in " + list)
	}
	for _, logins := range spec.Reprioritizers {
		if hasBlank(logins) {
			return nil, errors.New("claims: governance: empty login in reprioritizers")
		}
	}
	g := &Governance{leads: map[string][]string{}, areas: map[string]string{}, configFile: asciiLower(configFile)}
	for _, o := range owners {
		if o = asciiLower(o); !slices.Contains(g.owners, o) {
			g.owners = append(g.owners, o)
		}
	}
	if len(g.owners) == 0 {
		return nil, errors.New("claims: governance: no owners and no admins")
	}
	slices.Sort(g.owners)
	steering := spec.SteeringPaths
	if steering == nil {
		steering = DefaultSteeringPaths
	} else if len(steering) == 0 {
		return nil, errors.New("claims: governance: steering_paths is empty")
	}
	for _, p := range append(slices.Clone(steering), configFile) {
		g.steering = append(g.steering, asciiLower(p))
	}
	for area, m := range spec.Areas {
		g.areas[area] = asciiLower(m)
	}
	for area, logins := range spec.Reprioritizers {
		if _, ok := g.areas[area]; !ok {
			return nil, errors.New("claims: governance: reprioritizers area " + area + " has no areas entry")
		}
		for _, l := range logins {
			g.leads[area] = append(g.leads[area], asciiLower(l))
		}
	}
	return g, nil
}

// Owners returns the folded owner logins, sorted.
func (g *Governance) Owners() []string { return slices.Clone(g.owners) }

// IsOwner reports whether login is an owner, folding ASCII case.
func (g *Governance) IsOwner(login string) bool {
	return slices.Contains(g.owners, asciiLower(login))
}

// IsReprioritizer reports whether login is an owner or a lead of an area that
// the task's labels or paths match. A claim gives no extra right.
func (g *Governance) IsReprioritizer(login string, labels, paths []string) bool {
	if g.IsOwner(login) {
		return true
	}
	login = asciiLower(login)
	for area, logins := range g.leads {
		if !slices.Contains(logins, login) {
			continue
		}
		kind, val, _ := strings.Cut(g.areas[area], ":")
		switch kind {
		case "label":
			if slices.ContainsFunc(labels, func(l string) bool { return asciiLower(l) == val }) {
				return true
			}
		case "path":
			if slices.ContainsFunc(paths, func(p string) bool { return matchPath(val, asciiLower(p)) }) {
				return true
			}
		}
	}
	return false
}

// IsSteering reports whether path is a steering file: an exact entry, or under
// a directory entry that ends in "/". Case folds (Q-T141-3).
func (g *Governance) IsSteering(path string) bool {
	path = asciiLower(path)
	return slices.ContainsFunc(g.steering, func(e string) bool { return matchPath(e, path) })
}

// hasBlank reports whether any login is empty or only spaces.
func hasBlank(logins []string) bool {
	return slices.ContainsFunc(logins, func(l string) bool { return strings.Trim(l, " ") == "" })
}

// matchPath matches a folded path against a folded entry: exact, or a prefix
// when the entry ends in "/".
func matchPath(entry, path string) bool {
	if strings.HasSuffix(entry, "/") {
		return strings.HasPrefix(path, entry)
	}
	return path == entry
}
