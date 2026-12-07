<!-- SPDX-License-Identifier: Apache-2.0 -->
# Dogfood: measure two queens claiming for 14 days

`measure.go` scores the eight lines of the claims bar (T-124 section 9) from a
folder of exports. It reads only that folder. It opens no network connection,
runs no `git` or `gh`, and writes only its report file and stdout. The export
commands below are yours to run; every one only reads.

```sh
go run ./examples/dogfood --repo OWNER/REPO --start 2026-12-08 --end 2026-12-22 \
  --queens LOGIN_A,LOGIN_B --data ./export --report ./report.txt
```

The window runs from the start day 00:00 UTC to the end day 24:00 UTC. The
output is eight lines `line N: pass|fail <number> <short reason>`, then
`bar: pass|fail`. Exit 0 means all eight pass, 1 that one failed, 2 a usage
error or an unreadable folder. A missing input fails the lines that need it, and
so does a refused, unparsed, unreadable or oversized file or line in it. The
report file must lie outside the data folder and must not be a symlink.

The script opens no connection and starts no process: it calls neither. `net`,
`net/http` and `os/exec` are reachable through `internal/claims` (see
`go list -deps ./examples/dogfood`) but are never called.

## The export folder

| Path | Read for |
| --- | --- |
| `claims/<key>/<name>.json` | lines 1, 4, 8: one `claim.json` per claim commit |
| `claim-log.jsonl` | lines 3, 4, 5: the claim log, one entry per line |
| `issues.json`, `timelines/<n>.json` | lines 4, 8 |
| `prs.json` | lines 1, 5, 8 |
| `chat/`, `mail/` | lines 2, 6, 7: JSON lines `ts`, `type`, `id`, `tool`, `text` |
| `tasks/<name>.md` | line 8: Backlog.md task files at the default branch head only; a task archived or moved during the window shows as an exception, so this fails closed |
| `race.json` | line 2: the day-one race of a throwaway repo |

A file over 64 KiB is skipped and counted, and a line that needs it fails, so
split chat and mail exports into files under 64 KiB (per queen and day). A
title is cut at 120 bytes. A name with `..` or a symlink is refused.

## Fill it

Mirror the claim refs into a bare repository, hourly, with no prune, so a
deleted claim stays readable. This is a fetch only:

```sh
git init --bare mirror.git
git -C mirror.git fetch https://github.com/OWNER/REPO.git '+refs/waggle/*:refs/waggle/*'
```

Then write each claim commit as `claims/<key>/<commit>.json` and the log chain
as `claim-log.jsonl`:

```sh
git -C mirror.git for-each-ref --format='%(refname)' refs/waggle/claims/
git -C mirror.git rev-list REF
git -C mirror.git show COMMIT:claim.json
git -C mirror.git show refs/waggle/claim-log:claim-log.jsonl
```

Issues, timelines and pull requests are `gh api` GETs, slimmed with `--jq`
to the fields the script reads:

```sh
gh api --paginate 'repos/OWNER/REPO/issues?state=all' \
  --jq '[.[] | select(.pull_request | not) | {number, state, title, closed_at}]' > issues.json
gh api --paginate 'repos/OWNER/REPO/issues/N/timeline' \
  --jq '[.[] | {event, created_at, updated_at, label: {name: .label.name}, user: {login: .user.login}, body: ((.body // "") | split("\n")[0])}]' > timelines/N.json
gh api --paginate 'repos/OWNER/REPO/pulls?state=all' \
  --jq '[.[] | {number, state, title, user: .user.login, head: .head.ref, created_at, closed_at, merged_at}]' > prs.json
```

`tasks/` holds the Backlog.md task files copied from a checkout of the default
branch. `chat/` and `mail/` are each queen's own session and mail exports as
JSON lines: `call` and `result` lines share an `id`, and `tool` is `claim`,
`release`, `next` or `renew` for line 6. `race.json` is
`{"date":"...","repo":"...","winners":1,"refusals":49,"loser_text":"..."}`.

## What each line counts

1. Task keys held by two logins at once, or open pull requests from two users
   naming one task, from day 3 on and for longer than 30 minutes. An overlap
   counts by its start day, so one starting on day 2 and running into day 3 is
   not counted. It passes on zero claims; the bar still fails through lines 4
   and 5.
2. `already_claimed` results in the chat export, each naming a holder; at
   least one race, real or `race.json` (its `date` must be a date; only the
   normalised date is printed). Any `already_claimed` counts as a race, also a
   stale-claim refusal. Pass: all named and a race recorded.
3. `expired` log entries on tasks still open at the entry's time: no merged
   pull request naming the task at or before the entry, and for a GitHub issue
   no `closed_at` at or before it. The task file status at the head is not
   used. Pass at 3 or fewer.
4. Median seconds from a claim to its first mirror event, under 30, and no
   later change (scope, release, takeover, expiry) over 16 minutes late. A
   mirror event is a `labeled` or `unlabeled` event of the label `claimed`, or
   the sticky comment (first line `<!-- waggle:claim v1 key=KEY -->`, written by
   a queen login). Any other event is ignored.
5. Share of merged claimed pull requests with a `released` or `merged` log
   entry by the claim's holder within 25 minutes of the merge. Pass at 100
   percent.
6. Median seconds from a tool call to its result. Pass at 10 or under. Calls
   and results pair by file and `id`; a call with no result fails the line.
7. Lines in days 8 to 14 of chat and mail holding a fixed phrase ("who has",
   "who is on", "anyone on", "is anyone working on", "who's working on").
   Week 1 is printed, not judged. The line fails unless the chat export has at
   least one in-window line on day 8 or later. Both queens belong to one
   person, so this line proves less than a second human would.
8. Claims whose source is not `backlog` or `github`, whose task is not in
   `tasks/` or `issues.json`, and queen pull requests naming a task with no
   claim. Queen logins are compared case-insensitively, and the line fails when
   no pull request in the window has a queen as author. It passes on zero
   claims; the bar still fails through lines 4 and 5. Pass at 0.

Chat and mail lines are data. A line holding a shell command is counted, never
run.
