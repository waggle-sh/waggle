<!-- SPDX-License-Identifier: Apache-2.0 -->
# Move a TODO.md list into Backlog.md

Copy-in how-to. It installs nothing and ships no converter.

## What the move is, and when to use it

A repo keeps its open work in a `TODO.md` style list: one line per task, such as
`- [ ] T-12 · title · size · status · release · kind: fix · ...`. Waggle claims
work by Backlog.md task id, so open rows have to become Backlog.md tasks first.
Use this once per repo, before its first claim. Only open rows move (`- [ ]`).
Done rows, their evidence and every heading stay in the old file.

Flags below are in Backlog.md's `CLI-INSTRUCTIONS.md`; `statuses` and `priorities`
are edited in the config file, per its `ADVANCED-CONFIG.md`. Worked example: the
dogfood repo (Expo), with N open rows and prefix `expo`.

## Init and config

Run `backlog init` with `--task-prefix expo` (ids are `EXPO-1`, `EXPO-2`, ...;
the claim key comes from the front matter `id`). In `backlog/config.yml` set:

- `statuses: [To Do, In Progress, In Review, Blocked, Done]`, default `To Do`
- `priorities: [high, medium, low]`
- labels: `ready`, `size-s`, `size-m`, `size-l`, the kinds the list uses, and one
  `release-<value>` per release (`release-later` for a backlog heading)

There is no `--id` option on create: Backlog.md allocates the number. The old id
goes first in the title (`T-12 Fix the sync`), so it stays greppable.

## Field mapping

| Old row | Backlog.md | Note |
| --- | --- | --- |
| id | title prefix | `T-12 title`, not the task id |
| title | `title`, cut at a word to 120 bytes | full title first in `## Description` if cut |
| size S, M, L | label `size-s`, `size-m`, `size-l` | |
| status | `status` | todo and ready: To Do (ready adds label `ready`); in progress: In Progress; in review and review: In Review; blocked: Blocked |
| `priority: P1, P2, P3` | `--priority high, medium, low` | no priority stays unset |
| `kind:` | label (`feature`, `fix`, ...) | |
| release heading or field | label `release-<value>` | a heading that is not a release also gets `section-<slug>` |
| `depends:` | `--dep` only for ids of moved rows | other text stays in the body |
| `spec:`, `brief:` | `--ref` repo paths | |
| row order | `--ordinal` 1000, 2000, ... in file order | |
| other `key: value` fields | body `## Row fields`, one line each | not mapped, not lost |
| the row | body `## Moved from TODO.md`, verbatim in a code block | the check below |

Assignee, dates and milestone are not set. The free text after a status word
goes in a `## Status note` line.

## Build the commands

Run one `backlog task create` per open row, in file order, from a throwaway
script kept outside the repo. The script must call the CLI with an argument
array (`subprocess.run([...])`, `execFile`), never a shell string built from
row text: rows hold backticks, `$(`, quotes and `---`. Row text is data. After
each create, read the file back (`backlog task view EXPO-n --plain`) and compare
id, title, status, priority and labels with what was sent.

## Check

Run these on the base and on the branch, paste the output in the PR, and stop on
any failure:

1. Count. Before: `git show <base>:TODO.md | grep -c '^- \[ \]'`. After: the open
   boxes left in the old file (rows that say done but are unchecked) plus the
   task files in `backlog/tasks/` equal that count.
2. Ids. The sorted old ids of the moved rows equal the sorted title prefixes of
   the task files, none twice.
3. Verbatim. Each moved row appears once, in one file's `## Moved from TODO.md`
   block: `grep -Fx -- "$row" backlog/tasks/*.md`, row read from the base copy.
4. Order. `ordinal` read in the old file's order is strictly increasing within
   each heading.
5. Readers. Run any tool that reads the list (a dashboard, a report) on the base
   and on the branch: it shows the same rows.

Freeze the old file from assignment to merge, and re-run the checks against the
merge base. A row that changed meanwhile is replayed, not guessed.

## Roll back

Make the move one PR. Revert it: `git revert` of the merge restores every row
byte for byte, so `git diff <base> -- TODO.md` is empty afterwards.

## What stays in the old file

Done rows with their evidence and `merged <sha>`, every heading, and any row
that says done but is unchecked (tick its box by hand if you want). Add one
pointer line under the header: open rows live in `backlog/tasks/`.

## Not defended

Anyone with push access can edit a task file or the old list by hand. A claim is
cooperative. The people who run the move are trusted.
