package timeline

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
)

// FetchTimeout is the longest one poll waits for a GitHub API response.
// The GraphQL query combining the four searches usually returns in a few seconds, but if no
// response comes back, e.g. due to a network outage, the poll's self-clocking stops, so the
// request is cut off at a value well shorter than the interval (5 minutes by default).
const FetchTimeout = 60 * time.Second

// Fetcher searches the PRs / issues you are involved in. Replaced in tests.
type Fetcher interface {
	Search(ctx context.Context, since time.Time) (github.SearchResult, error)
}

// Poll is the start time and search range start of one poll.
// Both the TUI and -dump create it with StartPoll, search with Fetch, and pass the same value
// to Apply.
type Poll struct {
	StartedAt time.Time
	Since     time.Time
}

// StartPoll decides the search range of a poll started at startedAt.
func (t *Tracker) StartPoll(startedAt time.Time) Poll {
	return Poll{StartedAt: startedAt, Since: t.Since()}
}

// Fetch searches p's search range, cutting it off after timeout.
func (p Poll) Fetch(fetcher Fetcher, timeout time.Duration) (github.SearchResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return fetcher.Search(ctx, p.Since)
}

// MissingResultsWarning returns a message saying that part of the results could not be fetched.
// It returns an empty string if nothing failed to be fetched.
func MissingResultsWarning(result github.SearchResult) string {
	if len(result.PartialErrors) == 0 {
		return ""
	}
	return "some results are missing: " + strings.Join(result.PartialErrors, "; ")
}

// TruncatedWarning returns a message saying that results were missed because the search hit its
// result limit. It returns an empty string if nothing was missed.
func TruncatedWarning(result github.SearchResult) string {
	if !result.Truncated {
		return ""
	}
	return fmt.Sprintf("some results were truncated: over %d hits", github.MaxSearchHits)
}
