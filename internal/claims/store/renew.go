// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Causes a claim was not renewed.
const (
	LostMoved     = "moved"
	LostGone      = "gone"
	LostNotHolder = "not-holder"
)

// Lost is a claim a renewal did not renew.
type Lost struct{ Key, Cause string }

// Renewal is the outcome of RenewMany. Renewed carries the new oids.
type Renewal struct {
	Renewed []Claim
	Lost    []Lost
}

// preflightRenew checks the batch and splits it into the claims held by as
// (in order) and the ones that are not (cause not-holder). No git runs.
func preflightRenew(as string, held []Claim) (mine []Claim, lost []Lost, err error) {
	if len(held) > MaxRenewBatch {
		return nil, nil, fmt.Errorf("%d claims: %w", len(held), ErrTooMany)
	}
	seen := map[string]bool{}
	for _, c := range held {
		if _, err := checkClaim(c); err != nil {
			return nil, nil, err
		}
		if seen[c.Key] {
			return nil, nil, wrap(c.Key, errors.New("claim listed twice"))
		}
		seen[c.Key] = true
		if asciiEqualFold(as, c.Record.Holder) {
			mine = append(mine, c)
		} else {
			lost = append(lost, Lost{c.Key, LostNotHolder})
		}
	}
	return mine, lost, nil
}

// RenewMany renews every claim in held that as holds, in one atomic push with
// a lease per ref. A rejected push is classified by one fresh read: the refs
// that moved or went away are dropped and reported, and the push is retried
// without them, at most maxRounds times.
func (s *Store) RenewMany(ctx context.Context, as string, ttl time.Duration, held []Claim) (Renewal, error) {
	mine, lost, err := preflightRenew(as, held)
	if err != nil {
		return Renewal{}, err
	}
	out := Renewal{Lost: lost}
	if len(mine) == 0 {
		return out, nil
	}
	if err := ctx.Err(); err != nil {
		return Renewal{}, err
	}
	now := s.now()
	next := make([]Claim, len(mine)) // the renewed claims, same order as mine
	for i, c := range mine {
		rec := c.Record.Renewed(now, ttl)
		files, err := buildClaimFiles(rec)
		if err != nil {
			return Renewal{}, err
		}
		oid, err := s.writeCommit(ctx, files, c.OID, "claim "+c.Key)
		if err != nil {
			return Renewal{}, err
		}
		next[i] = Claim{Key: c.Key, Ref: c.Ref, OID: oid, Record: rec}
	}
	for round := 0; round <= maxRounds && len(mine) > 0; round++ {
		if round > 0 {
			if err := sleepBackoff(ctx); err != nil {
				return out, err
			}
		}
		ws := make([]refWrite, len(mine))
		for i, c := range mine {
			ws[i] = refWrite{Ref: c.Ref, New: next[i].OID, Expected: c.OID}
		}
		porc, err := s.pushWrites(ctx, ws)
		if err == nil {
			out.Renewed = append(out.Renewed, next...)
			return out, nil
		}
		if ctx.Err() != nil || len(parsePorcelain(porc)) == 0 {
			return out, err
		}
		if mine, next, err = s.dropMoved(ctx, mine, next, &out); err != nil {
			return out, err
		}
	}
	if len(mine) > 0 {
		return out, errors.New("claims store: renew kept being rejected")
	}
	return out, nil
}

// dropMoved reads the remote once and moves every claim whose ref is not at
// the expected oid to out.Lost. It returns the claims still to push.
func (s *Store) dropMoved(ctx context.Context, mine, next []Claim, out *Renewal) ([]Claim, []Claim, error) {
	refs := make([]string, len(mine))
	for i, c := range mine {
		refs[i] = c.Ref
	}
	cur, err := s.readRefs(ctx, refs...)
	if err != nil {
		return nil, nil, err
	}
	var keepMine, keepNext []Claim
	for i, c := range mine {
		switch got := cur.Refs[c.Key]; {
		case got == c.OID:
			keepMine, keepNext = append(keepMine, c), append(keepNext, next[i])
		case got == "":
			out.Lost = append(out.Lost, Lost{c.Key, LostGone})
		default:
			out.Lost = append(out.Lost, Lost{c.Key, LostMoved})
		}
	}
	return keepMine, keepNext, nil
}
