<!-- SPDX-License-Identifier: Apache-2.0 -->
# The claims sweep as a systemd timer

`waggle sweep` expires stale claims, repairs the issue mirror and announces
vanished claims. These files run it every 15 minutes for one repository:

- `waggle-sweep.timer`: `OnCalendar=*:0/15`, `Persistent=true`,
  `RandomizedDelaySec=60`.
- `waggle-sweep.service`: a oneshot run as a dedicated user, sandboxed with
  `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes` and
  `NoNewPrivileges=yes`.
- `waggle-sweep-run.sh`: takes a lock with `flock -n`, makes a fresh
  empty repository with one remote and the default branch head at depth 1
  with no file contents (no clone; task files load on demand), and runs the
  pinned binary with `--repo`.

The sweep runs only the binary you built below. It never checks out or runs
code from a pull request. One timer serves one repository; install a second
copy under another name for a second repository.

Before you start, the Head Keeper does the token steps of Q-T132-5 in
`.waggle/hive/tasks/T-132.md` (create the token, store it, tell the queen).
This guide never holds a token value.

## Install

Run these as root on the host. Needs `git`, `flock` (util-linux), Go 1.23 or
later and systemd.

1. Create the user.

   ```sh
   useradd --system --home-dir /var/lib/waggle-sweep --shell /usr/sbin/nologin waggle-sweep
   ```

2. Create the directories. The state directory is made by the unit.

   ```sh
   install -d -m 0755 /opt/waggle-sweep /etc/waggle-sweep
   ```

3. Build the pinned binary. Pick one full commit id of a reviewed `main` and
   write it down; never build from a branch name.

   ```sh
   git clone https://github.com/waggle-sh/waggle.git /tmp/waggle-build
   git -C /tmp/waggle-build checkout --detach <commit>
   (cd /tmp/waggle-build && go build -o /opt/waggle-sweep/waggle ./cmd/waggle)
   install -m 0755 /tmp/waggle-build/examples/sweep/waggle-sweep-run.sh /opt/waggle-sweep/
   install -m 0644 /tmp/waggle-build/examples/sweep/waggle-sweep.service /tmp/waggle-build/examples/sweep/waggle-sweep.timer /etc/systemd/system/
   rm -rf /tmp/waggle-build
   ```

   To upgrade, repeat this step with a new commit id.

4. Write the environment file `/etc/waggle-sweep/env`, owned by root, mode
   0600. Keys:

   - `GITHUB_TOKEN`: the sweep token (value from the deploy vault).
   - `GITHUB_REPOSITORY`: the one `owner/repo` to sweep.
   - `SWEEP_REMOTE`: optional remote name, default `origin`.

   ```sh
   install -m 0600 /dev/null /etc/waggle-sweep/env
   ```

   Then edit the file and add the three keys as `KEY=value` lines.

5. Check the units, then do one dry run as the service user. It writes
   nothing. Compare the plan with the live refs before you go on.

   ```sh
   systemd-analyze verify /etc/systemd/system/waggle-sweep.service /etc/systemd/system/waggle-sweep.timer
   systemctl daemon-reload
   systemd-run --wait --pipe -p User=waggle-sweep -p EnvironmentFile=/etc/waggle-sweep/env -p StateDirectory=waggle-sweep /opt/waggle-sweep/waggle-sweep-run.sh --dry-run
   ```

   The wrapper passes `--dry-run` on to `waggle sweep`. Do not start the
   service itself yet: that run is live.

6. Enable the timer.

   ```sh
   systemctl enable --now waggle-sweep.timer
   ```

## Stop

```sh
systemctl disable --now waggle-sweep.timer
```

A run already started finishes or hits its 5 minute deadline. To remove the
sweep, also delete the two unit files, `/opt/waggle-sweep`,
`/etc/waggle-sweep` and the user, and revoke the token.
