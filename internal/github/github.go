// Package github calls the GitHub search API with the same credentials as gh and fetches the
// PRs and issues you are involved in, along with each one's recent timeline events.
package github

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"
)

//go:embed search.graphql
var searchFragments string

//go:embed first_pages.graphql
var firstPagesOperation string

//go:embed next_page.graphql
var nextPageOperation string

//go:embed open_pull_requests.graphql
var openPullRequestsOperation string

// Each operation is sent as a separate document. go-gh's GraphQLClient cannot send an
// operationName, and with two operations in one document GitHub cannot decide which one to run and
// fails.
var (
	firstPagesQuery = firstPagesOperation + "\n" + searchFragments
	nextPageQuery   = nextPageOperation + "\n" + searchFragments
)

// searchPageSize is the number of results fetched per request for one search condition. The GraphQL
// cost is roughly proportional to this count, while from the second polling on the search range
// covers only the ten-odd minutes since the previous start, so there are usually just a few hits.
// It is 25 because that lowers the firstPages cost to 12 points and fetches exactly the 100
// results of MaxSearchHits in 4 pages.
const searchPageSize = 25

// maxSearchPages is the maximum number of pages fetched for one search condition. Without a limit,
// the cost and the gh calls would grow without bound when there are many hits, such as on the
// first polling with a long -since. It is 4 pages because fetching up to the limit for every search
// condition then costs 48 points, the same as when 100 results were fetched in a single page.
const maxSearchPages = 4

// MaxSearchHits is the maximum number of results fetched for one search condition. Hits beyond it
// are reported through SearchResult.Truncated.
const MaxSearchHits = searchPageSize * maxSearchPages

// Kind distinguishes a PR from an issue.
type Kind int

const (
	KindPullRequest Kind = iota
	KindIssue
)

// EventType is the type of a timeline event.
type EventType int

const (
	EventCommented EventType = iota
	EventApproved
	EventChangesRequested
	EventReviewed
	EventReplied // a review consisting only of replies to existing review threads
	EventCommitted
	EventMerged
	EventClosed
	EventReopened
	EventReviewRequested
	EventReadyForReview
	EventConvertedToDraft
	EventForcePushed
	EventAssigned
	EventReferenced // referenced from another PR / issue; the referencing one is Event.Source
	// EventUpdated is an update whose individual events could not be fetched. timeline.Tracker
	// creates it when updatedAt advanced only through operations that are not fetched, such as
	// editing the title or body. Actor is left empty because who did it is unknown.
	EventUpdated

	// EventTypeCount is the number of types. Add new types before it.
	EventTypeCount
)

// Event is a single occurrence on the timeline of a PR / issue.
type Event struct {
	// ID identifies the event: the oid for a commit, the node id otherwise.
	// Commits do not use the PullRequestCommit node id because they are matched by oid against
	// push activity.
	ID         string
	Type       EventType
	Actor      string // login of who did it; for a commit not linked to a GitHub user, the author name
	IsActorBot bool   // whether Actor is a bot
	Target     string // requested reviewer, assignee, etc.; only for types that have a target
	// Source is the referencing PR / issue. Set only for EventReferenced, and nil when the
	// referencing one could not be read. It is not put in Target because Target refers to a person
	// or team, and the renderer shows it as a user.
	Source *Ref
	At     time.Time
	// IsPushTimeUnknown indicates that a commit's At could not be replaced with the push time and
	// is still committedDate.
	IsPushTimeUnknown bool
}

// Ref points to a PR / issue.
type Ref struct {
	Kind   Kind
	Repo   string // owner/name
	Number int
}

// Item is a PR / issue hit by the search.
type Item struct {
	Kind        Kind
	Repo        string // owner/name
	Number      int
	Title       string
	URL         string
	State       string // OPEN / CLOSED / MERGED
	StateReason string // issues only; COMPLETED / NOT_PLANNED, etc.
	IsDraft     bool
	UpdatedAt   time.Time
	Events      []Event // oldest first

	headRepo string // PRs only; repository of the head branch (owner/name)
	headRef  string // PRs only; head branch name
}

// Key returns a string that uniquely identifies the PR / issue.
func (i Item) Key() string {
	return itemKey(i.Repo, i.Number)
}

func itemKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// SearchResult is the result of one search.
type SearchResult struct {
	Viewer string // login of the authenticated user
	Items  []Item // most recently updated first
	// Truncated indicates that some search condition had more than MaxSearchHits hits, so some
	// results were missed.
	Truncated bool
	// PartialErrors holds the messages for parts of the result that could not be fetched
	// (deduplicated). GraphQL errors occur, for example, when gh's token is not authorized for
	// PRs / issues in an org that enforces SAML SSO. If push could not be fetched for some PRs,
	// their count is included too.
	PartialErrors []string
}

// MaxOpenPullRequests is the maximum number of PRs in the open PR list. Sorted by most recent
// updatedAt, the PRs you want to see usually fit within about 20, and 50 leaves room above that.
const MaxOpenPullRequests = 50

// OpenPullRequests is the list of open PRs you are involved in.
type OpenPullRequests struct {
	Items      []OpenPullRequest // most recent updatedAt first, up to MaxOpenPullRequests
	TotalCount int               // number of search hits; if more than Items plus NumUnreadable, the rest did not fit
	// NumUnreadable is the number of PRs the search hit but whose contents could not be read. The
	// response node is empty, for example, when gh's token is not authorized for PRs in an org that
	// enforces SAML SSO.
	NumUnreadable int
	// PartialErrors holds the messages explaining why PRs could not be read (deduplicated).
	PartialErrors []string
}

// ErrOpenPullRequestsUnsupported indicates that GitHub does not accept the search for the open PR
// list (ISSUE_ADVANCED). It happens depending on the GitHub Enterprise Server version, and
// retrying does not change it.
var ErrOpenPullRequestsUnsupported = errors.New("this GitHub host cannot search open pull requests")

// OpenPullRequest is a PR in the list, together with why it is listed. The Item's Events is empty.
type OpenPullRequest struct {
	Item
	Involvement Involvement
	// HasHumanReview reports whether a person other than the author has submitted a review. Bot
	// reviews are not counted.
	HasHumanReview bool
}

// Involvement is your relationship to an open PR that caused it to be listed. When several apply,
// the one defined first is chosen.
type Involvement int

const (
	// InvolvementUnknown is for PRs the search hit but whose relationship could not be determined
	// from the response. It happens, for example, when there are so many assignees that you are not
	// included in the response.
	InvolvementUnknown Involvement = iota
	InvolvementAuthor
	// InvolvementReviewRequested is for PRs where a review is requested from you personally.
	InvolvementReviewRequested
	InvolvementAssigned
	// InvolvementReviewed is for PRs you have submitted a review on. Reviews not yet submitted
	// (PENDING) are not counted.
	InvolvementReviewed
	// InvolvementTeamReviewRequested is for PRs with a review request to a team, with -team-reviews.
	// Whether you belong to the requested team is not checked. Since the PR matched the search
	// conditions and has no personal relationship, the request is assumed to be to your team.
	InvolvementTeamReviewRequested
)

// Client searches for PRs and issues you are involved in.
type Client struct {
	graphQL            *api.GraphQLClient
	rest               *api.RESTClient
	includeTeamReviews bool // whether to include review requests to your teams

	mu        sync.Mutex // guards pushCache
	pushCache map[branchKey]branchPushes
}

// NewClient creates a Client that calls the GitHub API with the same host and credentials as gh
// (GH_HOST, GH_TOKEN, gh auth login).
func NewClient(includeTeamReviews bool) (*Client, error) {
	// The host and token are resolved here instead of leaving it to each go-gh client, so that
	// gh auth token, run to read a token stored in the keyring, is not run twice for the GraphQL
	// and REST clients.
	host, _ := auth.DefaultHost()
	token, _ := auth.TokenForHost(host)
	if token == "" {
		return nil, fmt.Errorf("no GitHub token for %s: run `gh auth login` or set GH_TOKEN", host)
	}
	// GH_DEBUG is not read because, when it is set, go-gh writes HTTP logs to stderr and breaks the
	// TUI screen.
	return newClient(api.ClientOptions{Host: host, AuthToken: token, LogIgnoreEnv: true}, includeTeamReviews)
}

// newClient creates the GitHub API clients with opts. Tests replace opts.Transport so that GitHub
// is not called. Without opts.Transport, the GraphQL and REST clients share the connections of
// http.DefaultTransport.
func newClient(opts api.ClientOptions, includeTeamReviews bool) (*Client, error) {
	graphQL, err := api.NewGraphQLClient(opts)
	if err != nil {
		return nil, err
	}
	rest, err := api.NewRESTClient(opts)
	if err != nil {
		return nil, err
	}
	return &Client{graphQL: graphQL, rest: rest, includeTeamReviews: includeTeamReviews, pushCache: map[branchKey]branchPushes{}}, nil
}

// queryGraphQL runs query and returns the response's data and the messages in errors (partial
// errors).
func queryGraphQL[T any](ctx context.Context, client *api.GraphQLClient, query string, variables map[string]any) (*T, []string, error) {
	var data *T // stays nil if the response's data is null
	err := client.DoWithContext(ctx, query, variables, &data)
	var graphQLErr *api.GraphQLError
	switch {
	case errors.As(err, &graphQLErr):
		// PRs / issues without permission are listed in errors, and their nodes are empty.
		// Rather than failing everything because of one, the remaining results are used if there
		// is data.
		if data == nil {
			return nil, nil, err
		}
		// The path is not included so that messages for multiple nodes that failed for the same
		// reason collapse into one.
		var msgs []string
		for _, e := range graphQLErr.Errors {
			msgs = append(msgs, e.Message)
		}
		return data, msgs, nil
	case err != nil:
		return nil, nil, describeTimeout(ctx, err)
	case data == nil:
		return nil, nil, errors.New("GraphQL response has no data")
	}
	return data, nil, nil
}

// describeTimeout replaces the error of an API call cut off by ctx's deadline with an error that
// says it timed out. The http.Client error reads `Post "https://...": context deadline exceeded`,
// which is hard to recognize as a timeout.
func describeTimeout(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("GitHub API: timed out: %w", ctx.Err())
	}
	return err
}

// Search fetches the PRs and issues you are involved in that were updated at or after since.
// Even if the response has errors, it returns a partial result as long as there is data.
func (c *Client) Search(ctx context.Context, since time.Time) (SearchResult, error) {
	queries := searchQueries(since, c.includeTeamReviews)
	variables := map[string]any{"first": searchPageSize}
	for name, q := range queries {
		variables[name] = q
	}
	pages, partialErrors, err := queryGraphQL[firstPages](ctx, c.graphQL, firstPagesQuery, variables)
	if err != nil {
		return SearchResult{}, err
	}
	// Not used in map order, because then which search result is kept for a PR / issue duplicated
	// across conditions would change on every polling
	conns := pages.connections(slices.Sorted(maps.Keys(queries)))
	partialErrors = append(partialErrors, c.fetchRemainingPages(ctx, conns, queries)...)
	result := buildResult(pages.Viewer.Login, conns, partialErrors)
	if numFailed := c.retimeCommitsByPush(ctx, result.Items); numFailed > 0 {
		result.PartialErrors = append(result.PartialErrors, pushTimesUnavailableMessage(numFailed))
	}
	return result, nil
}

// fetchRemainingPages fetches the rest of each search condition that did not fit in the first page,
// up to maxSearchPages, appends it to conns, and returns messages for what could not be fetched.
// When a fetch fails, that search condition stops there and only what was fetched is used.
//
// A PR / issue updated between page fetches moves to an earlier page and may be missed this time.
// Its update time is then later than the start of this polling, so it falls in the search range of
// the next polling.
func (c *Client) fetchRemainingPages(ctx context.Context, conns []namedConnection, queries map[string]string) []string {
	var msgs []string
	for _, nc := range conns {
		conn := nc.conn
		for numPages := 1; numPages < maxSearchPages && conn.IssueCount > len(conn.Nodes) && conn.PageInfo.HasNextPage; numPages++ {
			page, pageErrors, err := queryGraphQL[nextPage](ctx, c.graphQL, nextPageQuery, map[string]any{
				"first": searchPageSize, "searchQuery": queries[nc.name], "after": conn.PageInfo.EndCursor,
			})
			msgs = append(msgs, pageErrors...)
			if err != nil {
				msgs = append(msgs, fmt.Sprintf("more %s results unavailable: %v", nc.name, err))
				break
			}
			conn.Nodes = append(conn.Nodes, page.Search.Nodes...)
			conn.PageInfo = page.Search.PageInfo
		}
	}
	return msgs
}

// retimeCommitsByPush replaces the times of PR commits with the times they were pushed, and
// returns the number of PRs whose pushes could not be fetched.
//
// committedDate is when the commit was made locally, so pushing several commits later makes it
// older than the push. Left as is, the commits of a PR seen for the first time would be discarded
// as before the start of the search range, and an already shown PR would order them by the old time.
// PRs whose pushes could not be fetched keep committedDate, and the search itself does not fail.
//
// Fetched pushes are cached per branch and refetched only when the branch's newest commit changes.
// They are not cached when replacement did not reach the newest commit: the activity API may lag
// and not yet include the latest push, and caching would leave it unreplaced until the next push.
//
// Fetches run in parallel. Results are written to a per-PR slot and applied only after all
// fetches finish, so writes to the slots take no lock.
func (c *Client) retimeCommitsByPush(ctx context.Context, items []Item) (numFailed int) {
	pushesByItem := make([][]push, len(items))
	errs := make([]error, len(items))
	var fetchTargets []int // indexes of items whose pushes are fetched

	c.mu.Lock()
	for i, item := range items {
		if !needsPushTimes(item) {
			continue
		}
		if cached, ok := c.pushCache[branchOf(item)]; ok && cached.newestCommit == newestCommitID(item) {
			pushesByItem[i] = cached.pushes
			continue
		}
		fetchTargets = append(fetchTargets, i)
	}
	c.mu.Unlock()

	slots := make(chan struct{}, pushFetchConcurrency)
	var wg sync.WaitGroup
	for _, i := range fetchTargets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			pushesByItem[i], errs[i] = fetchPushes(ctx, c.rest, items[i].headRepo, items[i].headRef)
		})
	}
	wg.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range items {
		if !needsPushTimes(items[i]) {
			continue
		}
		if errs[i] != nil {
			numFailed++
		}
		newestCommit := newestCommitID(items[i])
		if applyPushTimes(&items[i], pushesByItem[i]) {
			c.pushCache[branchOf(items[i])] = branchPushes{newestCommit: newestCommit, pushes: pushesByItem[i]}
		}
	}
	return numFailed
}

// pushTimesUnavailableMessage returns the PartialErrors message reporting the number of PRs whose
// pushes could not be fetched.
func pushTimesUnavailableMessage(numFailed int) string {
	if numFailed == 1 {
		return "push times unavailable for 1 pull request"
	}
	return fmt.Sprintf("push times unavailable for %d pull requests", numFailed)
}

// searchQueries returns the search query for each variable name in first_pages.graphql. The
// variable name also serves as the alias of the search result in the response's data. When adding
// a search condition, add it to first_pages.graphql as well.
func searchQueries(since time.Time, includeTeamReviews bool) map[string]string {
	common := fmt.Sprintf("updated:>=%s archived:false sort:updated-desc", since.UTC().Format(time.RFC3339))
	queries := map[string]string{}
	for _, c := range involvementConditions(includeTeamReviews) {
		q := c.qualifier + " " + common
		if c.isPullRequestOnly {
			q = "is:pr " + q
		}
		queries[c.name] = q
	}
	return queries
}

// involvementCondition is one search condition for finding PRs and issues you are involved in.
type involvementCondition struct {
	name              string // variable name in first_pages.graphql
	qualifier         string
	isPullRequestOnly bool // whether to add is:pr in the timeline search
}

// involvementConditions returns the search conditions shared by the timeline and the open PR list.
//
// Review requests are limited by default to user-review-requested (requests to you personally).
// review-requested also includes requests to teams, and in repositories where CODEOWNERS
// automatically assigns teams, it would mix in a large number of PRs you do not need to look at.
// reviewed-by is added because submitting a review removes the PR from review-requested, and the
// author's later replies and additional commits could no longer be followed.
func involvementConditions(includeTeamReviews bool) []involvementCondition {
	reviewRequested := "user-review-requested:@me"
	if includeTeamReviews {
		reviewRequested = "review-requested:@me"
	}
	return []involvementCondition{
		{name: "authored", qualifier: "author:@me"},
		{name: "assigned", qualifier: "assignee:@me"},
		{name: "reviewRequested", qualifier: reviewRequested, isPullRequestOnly: true},
		{name: "reviewedBy", qualifier: "reviewed-by:@me", isPullRequestOnly: true},
	}
}

// OpenPullRequests fetches the list of open PRs you are involved in. Even if some PRs cannot be
// read, it returns the ones that could.
//
// It is separate from Search so that -dump, which does not use the list, does not bear its fetch
// cost, its latency, or failures specific to the list. It is not an alias in firstPages either,
// because search is a non-null field: if the list search failed, the whole data would be null and
// the timeline could not be fetched either.
func (c *Client) OpenPullRequests(ctx context.Context) (*OpenPullRequests, error) {
	page, partialErrors, err := queryGraphQL[openPullRequestsPage](ctx, c.graphQL, openPullRequestsOperation, map[string]any{
		"searchQuery": openPullRequestsQuery(c.includeTeamReviews),
		"first":       MaxOpenPullRequests,
	})
	if isUnsupportedSearchType(err) {
		return nil, fmt.Errorf("%w: %w", ErrOpenPullRequestsUnsupported, err)
	}
	if err != nil {
		return nil, err
	}
	if page.Search == nil {
		return nil, errors.New("open pull requests: GraphQL response has no search")
	}
	return buildOpenPullRequests(page, c.includeTeamReviews, partialErrors), nil
}

// isUnsupportedSearchType reports whether err is a validation error caused by passing an unknown
// value to search's type. It checks extensions rather than the message text because GitHub may
// change the text without notice.
func isUnsupportedSearchType(err error) bool {
	var graphQLErr *api.GraphQLError
	if !errors.As(err, &graphQLErr) {
		return false
	}
	return slices.ContainsFunc(graphQLErr.Errors, func(e api.GraphQLErrorItem) bool {
		return e.Extensions["code"] == "argumentLiteralsIncompatible" && e.Extensions["argumentName"] == "type"
	})
}

// openPullRequestsQuery returns the search query for open PRs you are involved in. It joins the
// same conditions as the timeline with OR. It is not put in searchQueries because
// fetchRemainingPages fetches the rest of those searches with nextPage, which uses type: ISSUE, and
// that returns 0 results for this query containing OR.
func openPullRequestsQuery(includeTeamReviews bool) string {
	var qualifiers []string
	for _, c := range involvementConditions(includeTeamReviews) {
		qualifiers = append(qualifiers, c.qualifier)
	}
	return "is:pr is:open archived:false (" + strings.Join(qualifiers, " OR ") + ") sort:updated-desc"
}
