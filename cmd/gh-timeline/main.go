// Command gh-timeline is a TUI that streams updates to the GitHub PRs / issues you are involved
// in, in chronological order.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
	"github.com/ToshihitoKon/gh-timeline/internal/ui"
)

// version has the tag name (such as v0.1.0) embedded by GoReleaser at build time with
// -ldflags "-X main.version=...".
var version = "dev"

// resolveVersion returns the version to display.
func resolveVersion() string {
	info, _ := debug.ReadBuildInfo()
	return pickVersion(version, info)
}

// pickVersion prefers the version embedded with ldflags. A build with go install gets no ldflags
// and stays "dev", so it then uses the module version Go embeds (such as v0.1.0).
// info is nil when the build info could not be read.
func pickVersion(embedded string, info *debug.BuildInfo) string {
	if embedded != "dev" {
		return embedded
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return embedded
}

// minInterval is the lower bound of the polling interval. The GraphQL cost of one poll is usually
// 13 points, 12 for the timeline and 1 for the list of open PRs, but it becomes 49 points when
// every timeline search condition fetches further pages up to github.MaxSearchHits, and the lower
// bound is set for that case.
// A 30-second interval costs 5,880 points per hour, exceeding the 5,000-point limit and stopping
// even other gh commands that use the same token. A 1-minute interval costs 2,940 points,
// leaving room for other gh commands.
const minInterval = time.Minute

func main() {
	interval := flag.Duration("interval", 5*time.Minute, "polling interval")
	lookback := flag.Duration("since", 30*time.Minute, "how far back to look on the first poll")
	includeTeamReviews := flag.Bool("team-reviews", false, "also follow PRs whose review is requested from your teams")
	showURL := flag.Bool("show-url", false, "show the URL under each pull request and issue")
	dump := flag.Bool("dump", false, "print updates once and exit, without starting the TUI")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(resolveVersion())
		return
	}
	if err := checkFlags(*interval, *lookback); err != nil {
		fmt.Fprintln(os.Stderr, "gh-timeline:", err)
		os.Exit(2)
	}
	client, err := github.NewClient(*includeTeamReviews)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gh-timeline:", err)
		os.Exit(1)
	}
	tracker := timeline.NewTracker(time.Now().Add(-*lookback))

	if *dump {
		if err := runDump(os.Stdout, os.Stderr, client, tracker, time.Now(), *showURL, timeline.FetchTimeout); err != nil {
			fmt.Fprintln(os.Stderr, "gh-timeline:", err)
			os.Exit(1)
		}
		return
	}

	// WithMouseCellMotion, which captures mouse events, disables the terminal's drag selection, so
	// this only enters the alternate screen and leaves the wheel to the terminal feature that
	// converts it into ↑/↓ keys.
	p := tea.NewProgram(ui.NewModel(client, tracker, *interval, *showURL), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "gh-timeline:", err)
		os.Exit(1)
	}
}

// checkFlags checks that the flag values are within the accepted ranges.
func checkFlags(interval, lookback time.Duration) error {
	if interval < minInterval {
		return fmt.Errorf("-interval must be at least %s", minInterval)
	}
	if lookback < 0 {
		return errors.New("-since must not be negative")
	}
	return nil
}

// runDump prints, as text and without the TUI, the same content as a first poll started at
// startedAt. It writes updates and the truncation warning to stdout, and the notice that part of
// the results could not be fetched to stderr.
func runDump(stdout, stderr io.Writer, fetcher timeline.Fetcher, tracker *timeline.Tracker, startedAt time.Time, showURL bool, timeout time.Duration) error {
	poll := tracker.StartPoll(startedAt)
	result, err := poll.Fetch(fetcher, timeout)
	if err != nil {
		// Not wrapped again here, because github.Client already returns a timeout as "timed out".
		return err
	}
	batch := tracker.Apply(poll, result.Items)
	if warning := timeline.MissingResultsWarning(result); warning != "" {
		fmt.Fprintln(stderr, "gh-timeline:", warning)
	}
	if len(batch.Entries) == 0 {
		fmt.Fprintln(stdout, ui.NoUpdatesText(poll.Since))
	} else {
		fmt.Fprintln(stdout, ui.RenderBatches([]timeline.Batch{batch}, 0, ui.RenderOptions{Viewer: result.Viewer, ShowURL: showURL}))
	}
	if warning := timeline.TruncatedWarning(result); warning != "" {
		fmt.Fprintf(stdout, "(%s)\n", warning)
	}
	return nil
}
