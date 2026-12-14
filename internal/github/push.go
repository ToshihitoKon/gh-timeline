package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

// pushActivityPageSize is the number of pushes fetched for one branch.
// The commits to match are at most the latest 10 in timelineItems, so at most 10 pushes are
// needed, but creations and deletions of the same branch are mixed into the same list, so it
// leaves some margin.
const pushActivityPageSize = 30

// pushFetchConcurrency is the maximum number of PRs whose pushes are fetched at the same time.
// GitHub limits concurrent requests from the same user with its secondary rate limit, so this is
// kept small, within the range where it is still faster than fetching one at a time.
const pushFetchConcurrency = 4

// push is a single push to a branch.
type push struct {
	After string // the head commit after the push
	At    time.Time
}

// branchKey is a branch whose pushes are fetched.
type branchKey struct {
	repo string // owner/name
	ref  string // branch name
}

func branchOf(item Item) branchKey {
	return branchKey{repo: item.headRepo, ref: item.headRef}
}

// branchPushes are the pushes fetched when the latest commit on the branch was newestCommit.
type branchPushes struct {
	newestCommit string
	pushes       []push
}

// needsPushTimes reports whether the PR has commits whose times should be replaced with push
// times and whether its pushes can be fetched.
// An issue has no head branch, so it returns false here.
func needsPushTimes(item Item) bool {
	if item.headRepo == "" || item.headRef == "" {
		return false
	}
	return slices.ContainsFunc(item.Events, func(ev Event) bool { return ev.Type == EventCommitted })
}

// newestCommitID returns the oid of the PR's commit with the newest committedDate.
// Like applyPushTimes, it treats committedDate order as the order on the branch, and regards
// this commit as the head.
func newestCommitID(item Item) string {
	for _, ev := range slices.Backward(item.Events) {
		if ev.Type == EventCommitted {
			return ev.ID
		}
	}
	return ""
}

// fetchPushes returns the pushes to the ref branch of repo, oldest first.
func fetchPushes(ctx context.Context, rest *api.RESTClient, repo, ref string) ([]push, error) {
	query := url.Values{}
	query.Set("ref", "refs/heads/"+ref)
	query.Set("per_page", fmt.Sprint(pushActivityPageSize))
	var activities []struct {
		After        string    `json:"after"`
		Timestamp    time.Time `json:"timestamp"`
		ActivityType string    `json:"activity_type"`
	}
	if err := rest.DoWithContext(ctx, http.MethodGet, fmt.Sprintf("repos/%s/activity?%s", repo, query.Encode()), nil, &activities); err != nil {
		return nil, describeTimeout(ctx, err)
	}
	var pushes []push
	for _, a := range activities {
		switch a.ActivityType {
		// A push that created the branch, as with git push -u, is recorded as branch_creation, but
		// it contains commits, so it is treated as a push boundary. Leaving it out would count
		// those commits toward the next push.
		case "push", "force_push", "branch_creation":
			pushes = append(pushes, push{After: a.After, At: a.Timestamp})
		}
	}
	slices.SortStableFunc(pushes, func(a, b push) int { return a.At.Compare(b.At) })
	return pushes, nil
}

// applyPushTimes replaces the time of each commit with the time of the first push that contains
// it. A commit at or before the head after a push, and not contained in any earlier push, is
// regarded as contained in that push.
//
// Commits are ordered by treating committedDate order as the order on the branch.
// Even with rebase or cherry-pick, committedDate becomes the time of that operation, so the two
// orders usually match.
//
// It sets IsPushTimeUnknown on commits not assigned to any push, and reports whether all of them
// were replaced.
func applyPushTimes(item *Item, pushes []push) (isComplete bool) {
	var commits []*Event
	for i := range item.Events {
		if item.Events[i].Type == EventCommitted {
			commits = append(commits, &item.Events[i])
		}
	}
	next := 0 // the first commit not yet assigned to any push
	for _, p := range pushes {
		head := slices.IndexFunc(commits, func(ev *Event) bool { return ev.ID == p.After })
		if head < next {
			continue
		}
		for _, ev := range commits[next : head+1] {
			ev.At = p.At
		}
		next = head + 1
	}
	for _, ev := range commits[next:] {
		ev.IsPushTimeUnknown = true
	}
	sortByTime(item.Events)
	return next == len(commits)
}
