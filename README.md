# gh-timeline

A terminal UI that streams updates on the GitHub pull requests and issues you are involved in.

```text
gh-timeline — @you                       checked 14:05 · next 14:10 · every 5m0s
 timeline │ open PRs (54)
▐ --- 14:05 ---
▐ ● owner/repo IS#45 Something broken
▐ │   14:03 closed carol
▐ ● owner/repo PR#130 Fix typo
▐ │   14:01 review requested dave → you, erin

  --- 14:00 ---
  ● owner/repo PR#123 Add feature
  │   13:59 commented (2) bob
  │   13:58 approved alice
g/G: top/bottom  space: mark read  c: compress  tab: switch  r: refresh  q: quit
```

## What it shows

gh-timeline polls GitHub every 5 minutes for pull requests and issues that:

- you opened
- are assigned to you
- request your review (personally; add `-team-reviews` to include your teams)
- you have reviewed

Each `--- HH:MM ---` block groups events by pull request or issue. The one with the newest event comes first, and its events follow newest first. `-dump` prints the same lines without the marks at the left edge:

```text
--- 14:05 ---
owner/repo PR#130 Fix typo
  14:03 approved erin
  14:01 review requested dave → you, erin
owner/repo IS#42 Crash on startup
  13:58 commented frank
```

- `owner/repo PR#130 Fix typo`: the repository, number (`IS#` for issues), and title. The number is colored by state: green for open, gray for draft, purple for merged pull requests and issues closed as completed, red for other closed ones. In the TUI, the repository and number are underlined and link to the pull request or issue; click them to open it in your browser (the key to hold while clicking depends on your terminal)
- `14:01`: when it happened (`11/19 23:59` if it was on an earlier day)
- `review requested`: the action
- `dave`: who did it
- `→ you, erin`: who was asked to review or assigned, for those actions

With `-show-url`, the URL follows each heading:

```text
owner/repo PR#130 Fix typo
  https://github.com/owner/repo/pull/130
  14:03 approved erin
```

Consecutive events of the same kind by the same person are combined for `commented`, `reviewed`, `replied`, and `pushed N commits`, such as `commented (3)`, and for `review requested` and `assigned`, such as `→ bob, carol`. Other actions are shown one per line. Your own actions are dimmed, and so is the heading when all of its events are yours. In the TUI, actions by bots have 🤖 before the name, such as `commented 🤖renovate`.

Actions:

- `commented`, `approved`, `changes requested`, `reviewed`
- `replied`: replies to existing review comments
- `pushed N commits`, `force-pushed`
  - Commits made earlier and pushed later are shown too. Their time is when they were pushed, or when they were made if gh-timeline found the pull request in an earlier poll.
- `merged`, `closed`, `reopened`
- `review requested`, `assigned`
- `ready for review`, `converted to draft`
- `referenced in PR#12`: another pull request or issue mentions this one, such as with `Closes #34`
  - A pull request or issue in another repository is shown with its repository, as in `referenced in owner/repo PR#12`.
- `updated`: other changes such as title, body, or label edits
  - The person is shown as `-`, since gh-timeline does not know who made the change.

### Open pull requests

Press `Tab` in the TUI to switch to a list of the open pull requests you are involved in, as of the last poll. They are found with the same four conditions as the timeline, however long ago they were updated, and drafts are included. The most recently updated comes first:

```text
gh-timeline — @you                       checked 14:05 · next 14:10 · every 5m0s
 timeline │ open PRs (54)
54 open pull requests · as of 14:05
        14:03  yours      owner/repo PR#130 Fix typo
  12/04 17:35  requested  owner/repo PR#98 New parser
        11/16  reviewed   owner/repo PR#77 Add index
   2024/12/07  assigned   owner/other PR#3 Draft idea
  ...
  and 4 more
g/G: top/bottom  c: compress  tab: switch  r: refresh  q: quit
```

- `as of 14:05`: when the list was fetched. The date is added if it was on another day
- `14:03`: when the pull request was last updated. The older it is, the less precise: the time for today, the date and time for earlier this month, the date for earlier this year, and the year and date before that
- `yours`: why it is listed
  - `yours`: you opened it
  - `requested`: your review is requested from you personally. Shown in the same color as timeline actions
  - `assigned`: it is assigned to you
  - `reviewed`: you have submitted a review. Pending reviews do not count
  - `team`: with `-team-reviews`, none of the above, and its review is requested from a team. Shown in the same color as `requested` while no one other than the author has submitted a review. Reviews by bots do not count
  - `involved`: GitHub found it, but none of the above could be told from the response
  - If more than one applies, the first in this order is shown.
- `owner/repo PR#130 Fix typo`: the same heading as in the timeline. For drafts, the whole heading is gray
- `and 4 more`: shown when there are more than 50

The second line lists the tabs, with the one shown highlighted and the number of open pull requests next to `open PRs`. Press `Tab` again to go back to the timeline.

The list is fetched with each poll, separately from the timeline, so a slow or failed list does not hold up the timeline. `-dump` does not fetch it.

- If a fetch of the list fails, the previous list stays with `could not update:` and the reason under the first line.
- If some pull requests cannot be read, for example when your token is not authorized for an organization that enforces SAML SSO, the first line is followed by how many and why. They are not counted in `and N more`.
- If GitHub cannot search the list at all, for example on a GitHub Enterprise Server version without the advanced issue search, the tab says so and gh-timeline stops asking for it until restarted. The timeline keeps working.

## Install

Install the [GitHub CLI](https://cli.github.com/) and run `gh auth login` first. gh-timeline calls the GitHub API with the same account and host as `gh`: `GH_TOKEN` and `GH_HOST` if they are set, otherwise what you logged in to with `gh auth login`.

Install it as a gh extension:

```sh
gh extension install ToshihitoKon/gh-timeline
```

Upgrade with `gh extension upgrade timeline`.

You can also install it as a standalone command with Go. In that case, run `gh-timeline` instead of `gh timeline` in the examples below.

```sh
go install github.com/ToshihitoKon/gh-timeline/cmd/gh-timeline@latest
```

## Usage

```sh
gh timeline
```

On startup it shows activity from the last 30 minutes, then checks for new activity every 5 minutes.

```sh
# Look back 24 hours on startup and check every 2 minutes
gh timeline -since 24h -interval 2m

# Include review requests sent to your teams
gh timeline -team-reviews

# Print the current activity once without starting the TUI
gh timeline -dump
```

### Flags

- `-interval`: how often to check for updates (default `5m`, minimum `1m`)
- `-since`: how far back to look on startup (default `30m`, minimum `0`)
- `-team-reviews`: also follow pull requests whose review is requested from your teams
- `-show-url`: show the URL under each pull request and issue, in both the TUI and `-dump`
- `-dump`: print the first poll once and exit, without starting the TUI. It gives up with an error if the poll does not finish within a minute
- `-version`: print the version and exit

### Keys

- `↑` / `↓` / `PgUp` / `PgDn`: scroll
  - The mouse wheel also scrolls in terminals that send it as `↑` / `↓` in full-screen apps, as they do for `less`. Text can still be selected by dragging.
- `g` / `G`: jump to the top / bottom
- `Space`: mark everything shown as read
  - What the first successful poll finds on startup starts out as read.
- `Tab`: switch between the timeline and the list of open pull requests
  - Each keeps its own scroll position.
- `c`: turn compress mode on or off. It starts off, and `compressed` appears after the tabs while it is on
  - The timeline hides pull requests and issues that are now merged or closed, including their earlier activity from while they were open. Blocks left empty are hidden too.
  - The list of open pull requests shows only those highlighted in the reason column: `requested`, and `team` while no one has reviewed it. The first line shows how many of them there are, such as `2 of 54 open pull requests awaiting review`.
  - Both tabs go back to the top.
- `r`: check for updates now
- `q` / `Ctrl+C`: quit

While you are at the top, new blocks keep the view at the top. While you are reading older blocks, the view stays where you are. In compress mode, it can move by the lines hidden when a pull request or issue gets merged or closed.

If a poll fails or does not finish within a minute, the error appears in the footer and the next successful poll also picks up what the failed one missed.

If GitHub returns only part of the results, for example when your token is not authorized for an organization that enforces SAML SSO, a warning appears in the footer and the rest is shown. Later polls may not pick up what was missing. `-dump` prints the same warning to stderr.

## Tips

### Mouse wheel in tmux

With `set -g mouse on`, tmux does not pass the mouse wheel to full-screen apps that do not use the mouse, such as gh-timeline and `less`. To scroll them with the wheel, make tmux send the wheel as `↑` / `↓`, for example with [tmux-better-mouse-mode](https://github.com/NHDaly/tmux-better-mouse-mode):

```tmux
# Put these above the line that runs tpm
set -g @plugin 'nhdaly/tmux-better-mouse-mode'
set -g @emulate-scroll-for-no-mouse-alternate-buffer "on"
```

### Links in tmux

tmux passes the heading links to your terminal only when the terminal has the `hyperlinks` feature. Add this to `.tmux.conf`:

```tmux
set -as terminal-features ",*:hyperlinks"
```

Then reload the config with `tmux source-file ~/.tmux.conf` and detach and reattach, because tmux sets the features of a terminal when it attaches. `tmux display -p '#{client_termfeatures}'` lists `hyperlinks` once it takes effect. Without it, the headings cannot be clicked.

## Limitations

- Up to 100 results per search condition per poll. A warning appears in the footer, or at the end of the `-dump` output, if there are more.
- Up to 50 open pull requests in the list. The rest are counted in `and N more`.
- Per poll, up to the 10 most recent events per issue, and up to the 10 most recent reviews and the 10 most recent other events per pull request. Older ones are not shown.
- The timeline is kept in memory only. After a restart, it starts again from `-since`.
- Colors are tuned for dark terminal backgrounds.
