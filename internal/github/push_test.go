package github

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// prNode creates a search result node for a PR with commits c1 to c3, made between 01:00 and
// 01:59. earlierEvents are timelineItems nodes placed before the commits.
func prNode(number int, updatedAt, headRepo, headRef string, earlierEvents ...string) string {
	events := slices.Concat(earlierEvents, []string{
		`{"__typename": "PullRequestCommit", "commit": {"oid": "c1", "committedDate": "2026-11-20T01:00:00Z", "author": {"user": {"login": "me"}}}}`,
		`{"__typename": "PullRequestCommit", "commit": {"oid": "c2", "committedDate": "2026-11-20T01:10:00Z", "author": {"user": {"login": "me"}}}}`,
		`{"__typename": "PullRequestCommit", "commit": {"oid": "c3", "committedDate": "2026-11-20T01:20:00Z", "author": {"user": {"login": "me"}}}}`,
	})
	return fmt.Sprintf(`
	    {"__typename": "PullRequest", "number": %d, "title": "PR %d", "url": "https://github.com/o/r/pull/%d",
	     "state": "OPEN", "updatedAt": %q, "repository": {"nameWithOwner": "o/r"},
	     "headRefName": %q, "headRepository": {"nameWithOwner": %q},
	     "timelineItems": {"nodes": [%s]},
	     "reviews": {"nodes": []}}`, number, number, number, updatedAt, headRef, headRepo, strings.Join(events, ",\n"))
}

// authoredResponse creates a search response in which only the authored search hit nodes.
func authoredResponse(nodes ...string) string {
	return fmt.Sprintf(`{"data": {
	  "viewer": {"login": "me"},
	  "authored": {"issueCount": %d, "nodes": [%s]},
	  "assigned": {"issueCount": 0, "nodes": []},
	  "reviewRequested": {"issueCount": 0, "nodes": []},
	  "reviewedBy": {"issueCount": 0, "nodes": []}
	}}`, len(nodes), strings.Join(nodes, ","))
}

// pushedPRResponse returns a search result with one PR opened from a branch of a fork. The PR has
// 3 commits and one comment at 02:00 placed before them. Tests set updatedAt to the push time
// (such as 03:00).
func pushedPRResponse(updatedAt string) string {
	comment := `{"__typename": "IssueComment", "createdAt": "2026-11-20T02:00:00Z", "author": {"login": "alice"}}`
	return authoredResponse(prNode(1, updatedAt, "fork/r", "feature/x", comment))
}

// The activity API returns newest first. c1 and c2 are in the 02:30 push, and c3 is in the 02:59
// push.
const pushActivityResponse = `[
  {"after": "c3", "timestamp": "2026-11-20T02:59:00Z", "activity_type": "push"},
  {"after": "c2", "timestamp": "2026-11-20T02:30:00Z", "activity_type": "push"},
  {"after": "c0", "timestamp": "2026-11-20T00:00:00Z", "activity_type": "branch_creation"}
]`

// fakeGitHub returns searchResponse for searches and activityResponse for the activity API, and
// records activity API requests. The activity API is called from a separate goroutine per PR, so
// the records are guarded by mu.
type fakeGitHub struct {
	searchResponse   string
	activityResponse string
	activityStatus   int // 0 means 200

	mu            sync.Mutex
	activityCalls []string
}

func (f *fakeGitHub) handler() fakeAPI {
	return fakeAPI{
		graphQL: func(graphQLRequest) (int, string) { return http.StatusOK, f.searchResponse },
		rest: func(requestURI string) (int, string) {
			f.mu.Lock()
			f.activityCalls = append(f.activityCalls, requestURI)
			f.mu.Unlock()
			if f.activityStatus != 0 && f.activityStatus != http.StatusOK {
				return f.activityStatus, `{"message": "Not Found"}`
			}
			return http.StatusOK, f.activityResponse
		},
	}
}

func commitTimes(t *testing.T, item Item) []string {
	t.Helper()
	var times []string
	for _, ev := range item.Events {
		if ev.Type == EventCommitted {
			times = append(times, ev.At.UTC().Format("15:04"))
		}
	}
	return times
}

func TestClientSearch_RetimesCommitsToPushTime(t *testing.T) {
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: pushActivityResponse}
	got, err := newTestClient(t, gh.handler()).Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// For a PR from a fork, pushes are recorded in the fork's repository.
	want := "/repos/fork/r/activity?per_page=30&ref=refs%2Fheads%2Ffeature%2Fx"
	if len(gh.activityCalls) != 1 || gh.activityCalls[0] != want {
		t.Errorf("activity calls = %v, want [%s]", gh.activityCalls, want)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:30 02:59"; got != want {
		t.Errorf("commit times = %s, want %s", got, want)
	}
	if last := got.Items[0].Events[3]; last.Type != EventCommitted || !last.At.Equal(time.Date(2026, 11, 20, 2, 59, 0, 0, time.UTC)) {
		t.Errorf("last event = %+v, want the commit pushed at 02:59 (events re-sorted)", last)
	}
}

func TestClientSearch_TimesCommitsOfBranchCreationByThatPush(t *testing.T) {
	// c1 and c2 were pushed with git push -u, creating the branch, and c3 alone was pushed later.
	activity := `[
	  {"after": "c3", "timestamp": "2026-11-20T02:59:00Z", "activity_type": "push"},
	  {"after": "c2", "timestamp": "2026-11-20T02:30:00Z", "activity_type": "branch_creation"}
	]`
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: activity}
	got, err := newTestClient(t, gh.handler()).Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:30 02:59"; got != want {
		t.Errorf("commit times = %s, want %s", got, want)
	}
}

func TestClientSearch_SkipsPushWhoseHeadIsNotInPR(t *testing.T) {
	// The head of the 02:45 push is a commit that a later force push removed from the PR.
	// No commits are assigned to this push, and c2 is regarded as part of the same 02:59 push as c3.
	activity := `[
	  {"after": "c3", "timestamp": "2026-11-20T02:59:00Z", "activity_type": "force_push"},
	  {"after": "gone", "timestamp": "2026-11-20T02:45:00Z", "activity_type": "push"},
	  {"after": "c1", "timestamp": "2026-11-20T02:30:00Z", "activity_type": "branch_creation"}
	]`
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: activity}
	got, err := newTestClient(t, gh.handler()).Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:59 02:59"; got != want {
		t.Errorf("commit times = %s, want %s", got, want)
	}
}

func TestClientSearch_RetimesFirstSeenPREvenWhenACommentFollowsThePush(t *testing.T) {
	// A CI bot commented right after the push, so updatedAt became the time of the comment.
	response := strings.Replace(pushedPRResponse("2026-11-20T03:00:00Z"), `"createdAt": "2026-11-20T02:00:00Z"`, `"createdAt": "2026-11-20T03:00:00Z"`, 1)
	gh := &fakeGitHub{searchResponse: response, activityResponse: pushActivityResponse}
	got, err := newTestClient(t, gh.handler()).Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:30 02:59"; got != want {
		t.Errorf("commit times = %s, want push times %s", got, want)
	}
}

// pushTimeUnknownCommits returns the IDs of commits whose times could not be replaced with push
// times.
func pushTimeUnknownCommits(item Item) []string {
	var ids []string
	for _, ev := range item.Events {
		if ev.Type == EventCommitted && ev.IsPushTimeUnknown {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

func TestClientSearch_ReusesPushesWhileNewestCommitIsUnchanged(t *testing.T) {
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: pushActivityResponse}
	client := newTestClient(t, gh.handler())
	for poll := range 2 {
		got, err := client.Search(context.Background(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:30 02:59"; got != want {
			t.Errorf("poll %d: commit times = %s, want %s", poll, got, want)
		}
	}
	if len(gh.activityCalls) != 1 {
		t.Errorf("activity calls = %d, want 1 (cached while the head stays at c3)", len(gh.activityCalls))
	}
}

func TestClientSearch_RetimesCommitPushedLaterToShownPR(t *testing.T) {
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: pushActivityResponse}
	client := newTestClient(t, gh.handler())
	if _, err := client.Search(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}

	// At 03:30, after the PR was shown, c4, committed locally at 01:30, was pushed.
	c3 := `"oid": "c3", "committedDate": "2026-11-20T01:20:00Z", "author": {"user": {"login": "me"}}}}`
	c4 := `, {"__typename": "PullRequestCommit", "commit": {"oid": "c4", "committedDate": "2026-11-20T01:30:00Z", "author": {"user": {"login": "me"}}}}`
	gh.searchResponse = strings.Replace(pushedPRResponse("2026-11-20T03:30:00Z"), c3, c3+c4, 1)
	gh.activityResponse = `[{"after": "c4", "timestamp": "2026-11-20T03:30:00Z", "activity_type": "push"},` + strings.TrimPrefix(pushActivityResponse, "[")
	got, err := client.Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.activityCalls) != 2 {
		t.Errorf("activity calls = %d, want 2 (fetched again after the head moved to c4)", len(gh.activityCalls))
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "02:30 02:30 02:59 03:30"; got != want {
		t.Errorf("commit times = %s, want %s", got, want)
	}
}

func TestClientSearch_ReportsAndMarksCommitsWhenActivityFails(t *testing.T) {
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityStatus: http.StatusNotFound}
	client := newTestClient(t, gh.handler())
	got, err := client.Search(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("Search err = %v, want nil (activity failure does not fail the search)", err)
	}
	if want := []string{"push times unavailable for 1 pull request"}; !slices.Equal(got.PartialErrors, want) {
		t.Errorf("PartialErrors = %q, want %q", got.PartialErrors, want)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "01:00 01:10 01:20"; got != want {
		t.Errorf("commit times = %s, want committedDate %s", got, want)
	}
	if got, want := pushTimeUnknownCommits(got.Items[0]), []string{"c1", "c2", "c3"}; !slices.Equal(got, want) {
		t.Errorf("commits with unknown push time = %v, want %v", got, want)
	}

	// A failed result is not cached and is fetched again on the next search.
	gh.activityStatus, gh.activityResponse = http.StatusOK, pushActivityResponse
	got, err = client.Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.activityCalls) != 2 {
		t.Errorf("activity calls = %d, want 2", len(gh.activityCalls))
	}
	if len(got.PartialErrors) != 0 {
		t.Errorf("PartialErrors = %q, want none", got.PartialErrors)
	}
	if got := pushTimeUnknownCommits(got.Items[0]); len(got) != 0 {
		t.Errorf("commits with unknown push time = %v, want none", got)
	}
}

func TestClientSearch_RefetchesWhileNewestCommitIsMissingFromActivity(t *testing.T) {
	// The push of c3 is not reflected in the activity API yet.
	activity := `[{"after": "c2", "timestamp": "2026-11-20T02:30:00Z", "activity_type": "branch_creation"}]`
	gh := &fakeGitHub{searchResponse: pushedPRResponse("2026-11-20T03:00:00Z"), activityResponse: activity}
	client := newTestClient(t, gh.handler())
	got, err := client.Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.PartialErrors) != 0 {
		t.Errorf("PartialErrors = %q, want none (the fetch succeeded)", got.PartialErrors)
	}
	if got, want := strings.Join(commitTimes(t, got.Items[0]), " "), "01:20 02:30 02:30"; got != want {
		t.Errorf("commit times = %s, want %s (c3 keeps its committedDate)", got, want)
	}
	if got, want := pushTimeUnknownCommits(got.Items[0]), []string{"c3"}; !slices.Equal(got, want) {
		t.Errorf("commits with unknown push time = %v, want %v", got, want)
	}

	if _, err := client.Search(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(gh.activityCalls) != 2 {
		t.Errorf("activity calls = %d, want 2 (not cached until c3 is retimed)", len(gh.activityCalls))
	}
}

// prsResponse creates a search result returning n PRs opened from separate branches of the same
// repository.
func prsResponse(n int) string {
	nodes := make([]string, n)
	for i := range nodes {
		nodes[i] = prNode(i+1, "2026-11-20T03:00:00Z", "o/r", fmt.Sprintf("feature/%d", i+1))
	}
	return authoredResponse(nodes...)
}

func TestClientSearch_FetchesPushesOfEachNewPR(t *testing.T) {
	gh := &fakeGitHub{searchResponse: prsResponse(3), activityResponse: pushActivityResponse}
	got, err := newTestClient(t, gh.handler()).Search(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The calls run in parallel, so their order is not fixed.
	slices.Sort(gh.activityCalls)
	want := []string{
		"/repos/o/r/activity?per_page=30&ref=refs%2Fheads%2Ffeature%2F1",
		"/repos/o/r/activity?per_page=30&ref=refs%2Fheads%2Ffeature%2F2",
		"/repos/o/r/activity?per_page=30&ref=refs%2Fheads%2Ffeature%2F3",
	}
	if !slices.Equal(gh.activityCalls, want) {
		t.Errorf("activity calls = %v, want %v", gh.activityCalls, want)
	}
	for _, item := range got.Items {
		if got, want := strings.Join(commitTimes(t, item), " "), "02:30 02:30 02:59"; got != want {
			t.Errorf("%s commit times = %s, want %s", item.Key(), got, want)
		}
	}
}

// blockingGitHub holds activity API requests until release is closed, and records the maximum
// number of requests in flight at the same time. When the requests in flight reach
// pushFetchConcurrency, it closes reachedLimit.
type blockingGitHub struct {
	searchResponse string
	release        chan struct{}
	reachedLimit   chan struct{}

	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	calls       int
}

func newBlockingGitHub(searchResponse string) *blockingGitHub {
	return &blockingGitHub{searchResponse: searchResponse, release: make(chan struct{}), reachedLimit: make(chan struct{})}
}

func (g *blockingGitHub) handler() fakeAPI {
	return fakeAPI{
		graphQL: func(graphQLRequest) (int, string) { return http.StatusOK, g.searchResponse },
		rest:    func(string) (int, string) { return http.StatusOK, g.fetchActivity() },
	}
}

func (g *blockingGitHub) fetchActivity() string {
	g.mu.Lock()
	g.calls++
	g.inFlight++
	g.maxInFlight = max(g.maxInFlight, g.inFlight)
	if g.inFlight == pushFetchConcurrency {
		select {
		case <-g.reachedLimit:
		default:
			close(g.reachedLimit)
		}
	}
	g.mu.Unlock()

	<-g.release

	g.mu.Lock()
	g.inFlight--
	g.mu.Unlock()
	return pushActivityResponse
}

func TestClientSearch_FetchesPushesInParallelUpToLimit(t *testing.T) {
	numPRs := pushFetchConcurrency*2 + 1
	gh := newBlockingGitHub(prsResponse(numPRs))
	client := newTestClient(t, gh.handler())
	// server.Close waits for in-flight requests, so finish the requests before it, even when the
	// test fails partway through.
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gh.release) }) }
	t.Cleanup(release)

	var got SearchResult
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		got, err = client.Search(context.Background(), time.Now())
	}()

	select {
	case <-gh.reachedLimit:
	case <-time.After(5 * time.Second):
		t.Fatalf("activity calls never reached %d at once, want them run in parallel", pushFetchConcurrency)
	}
	release()
	<-done

	if err != nil {
		t.Fatal(err)
	}
	if gh.maxInFlight > pushFetchConcurrency {
		t.Errorf("max concurrent activity calls = %d, want at most %d", gh.maxInFlight, pushFetchConcurrency)
	}
	if gh.calls != numPRs {
		t.Errorf("activity calls = %d, want %d (one per PR)", gh.calls, numPRs)
	}
	for _, item := range got.Items {
		if got, want := strings.Join(commitTimes(t, item), " "), "02:30 02:30 02:59"; got != want {
			t.Errorf("%s commit times = %s, want %s", item.Key(), got, want)
		}
	}
}
