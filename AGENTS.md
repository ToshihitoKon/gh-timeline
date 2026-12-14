# PR titles and merging

- Merge PRs with squash merge
  - With a squash merge, the PR title becomes the commit on main as is, and release-please builds CHANGES.md and the release notes from that commit
- Write PR titles in the Conventional Commits format
  - Examples: `feat(ui): show labels`, `fix: ...`, `docs: ...`
  - `feat` and `fix` appear in CHANGES.md and bump the next version. `docs`, `chore`, `ci`, `test`, `refactor` and the like do not appear
- For changes that break how users use the tool, add `!` right after the type / scope in the title
  - Example: `feat!: drop the time from -dump event lines`
  - Covered: accepted flags, key bindings documented in the README or the footer, and the shape of the `-dump` output
  - Since nothing reads the TUI screen to drive itself, changes to the TUI's look (colors, symbols, line order) are not covered and are treated as `feat` / `fix`
  - Changing the meaning of undocumented keys (such as keys the bubbles viewport binds by default) is not covered either
  - Before 1.0, adding `!` still bumps only the minor version (`bump-minor-pre-major` in `release-please-config.json`)
- In a PR with a breaking change, put a commit override block in the body, and describe the old behavior, the new behavior and how to migrate in a `BREAKING CHANGE:` footer
  - release-please reads this block instead of the squash commit and lists it under "⚠ BREAKING CHANGES" in CHANGES.md and the release notes
  - Lines that follow the footer can be read as part of the migration notes, so do not put the footer at the very end of the PR body
  - Do not put the example in the PR template, because every PR that forgets to delete the template would then use the example
  - Example:

    ```text
    BEGIN_COMMIT_OVERRIDE
    feat!: drop the time from -dump event lines

    BREAKING CHANGE: `-dump` no longer prints the time on event lines. Before: `  14:01 commented alice`. After: `  commented alice`. Migration: use the time on the `--- HH:MM ---` line above, which is when the update was found.
    END_COMMIT_OVERRIDE
    ```
- Do not touch dependabot PRs
  - Their titles are `chore(deps): ...`, so they do not appear in CHANGES.md, and dependency updates alone do not create a release PR

# CHANGES.md

- Do not edit it by hand. release-please appends to it in the release PR
  - The sections for v0.2.0 and earlier were written by hand before release-please was introduced

# Releases

- When a `feat` / `fix` lands on main, release-please opens a release PR and updates it on every later merge
- When the release PR is merged, release-please creates the `vX.Y.Z` tag and a draft Release, and in the same `release-please` workflow GoReleaser uploads the binaries and then publishes the Release
  - A draft is never latest, so `gh extension install` / `gh extension upgrade` do not pick up a Release without binaries
  - Do not push tags by hand
  - If the GoReleaser job fails, rerun that job instead of publishing the draft by hand
  - GoReleaser finds the draft by its Release name, so keep release-please's Release name (`vX.Y.Z`, same as the tag) and `name_template` in `.goreleaser.yml` in sync
- Upload the binaries to the Release as is, named `gh-timeline-<os>-<arch>`. `gh extension install` / `gh extension upgrade` look for this name, so do not change the archive format or the name
