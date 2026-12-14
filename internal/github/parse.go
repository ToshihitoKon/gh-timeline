package github

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ghostLogin is the display name for a deleted account. It matches what GitHub shows on the web.
const ghostLogin = "ghost"

// firstPages is the data of a first_pages.graphql response.
type firstPages struct {
	Viewer struct{ Login string } `json:"viewer"`
	// searches holds the search results keyed by the alias given in first_pages.graphql (a key of
	// searchQueries). There is no field per search condition because that adds more places to
	// write each name, and JSON decoding silently drops the results of a condition whose field was
	// forgotten.
	searches map[string]*searchConnection
}

func (p *firstPages) UnmarshalJSON(data []byte) error {
	// Decode as a type without methods so that this UnmarshalJSON is not called again
	type viewerOnly firstPages
	if err := json.Unmarshal(data, (*viewerOnly)(p)); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &p.searches); err != nil {
		return err
	}
	delete(p.searches, "viewer")
	return nil
}

// namedConnection is the name of a search condition (a variable name in first_pages.graphql) and
// its search result.
type namedConnection struct {
	name string
	conn *searchConnection
}

// connections returns the search results for names in the order of names. A search result that
// is missing from the response or null becomes an empty result.
func (p *firstPages) connections(names []string) []namedConnection {
	conns := make([]namedConnection, 0, len(names))
	for _, name := range names {
		conn := p.searches[name]
		if conn == nil {
			conn = &searchConnection{}
		}
		conns = append(conns, namedConnection{name, conn})
	}
	return conns
}

// openPullRequestsPage is the data of an open_pull_requests.graphql response.
type openPullRequestsPage struct {
	Viewer struct{ Login string } `json:"viewer"`
	Search *struct {
		IssueCount int                  `json:"issueCount"`
		Nodes      []rawOpenPullRequest `json:"nodes"`
	} `json:"search"`
}

// rawOpenPullRequest is one search result in the list of open PRs. The fields describing the
// viewer's relationship to the PR are fetched only for this list.
type rawOpenPullRequest struct {
	rawItem
	Author                    *rawActor         `json:"author"` // null if the author's account was deleted
	ViewerDidAuthor           bool              `json:"viewerDidAuthor"`
	ViewerLatestReviewRequest *rawReviewRequest `json:"viewerLatestReviewRequest"` // null if there is no review request to the viewer
	ViewerLatestReview        *struct {
		State string `json:"state"`
	} `json:"viewerLatestReview"` // null if the viewer has no review
	Assignees struct {
		Nodes []rawActor `json:"nodes"`
	} `json:"assignees"`
	ReviewRequests struct {
		Nodes []rawReviewRequest `json:"nodes"`
	} `json:"reviewRequests"`
	LatestReviews struct {
		Nodes []rawLatestReview `json:"nodes"`
	} `json:"latestReviews"` // the latest one per person
}

type rawLatestReview struct {
	State  string    `json:"state"`
	Author *rawActor `json:"author"` // null if the account was deleted
}

type rawReviewRequest struct {
	RequestedReviewer *rawActor `json:"requestedReviewer"` // User / Team / Bot, etc. null if unreadable
}

// isToTeam reports whether r is a review request to a team.
func (r *rawReviewRequest) isToTeam() bool {
	return r != nil && r.RequestedReviewer != nil && r.RequestedReviewer.Typename == "Team"
}

// nextPage is the data of a next_page.graphql response.
type nextPage struct {
	Search searchConnection `json:"search"`
}

type searchConnection struct {
	IssueCount int `json:"issueCount"`
	PageInfo   struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []rawItem `json:"nodes"`
}

type rawActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
}

func (a *rawActor) isBot() bool {
	return a != nil && a.Typename == "Bot"
}

type rawItem struct {
	Typename    string    `json:"__typename"`
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	State       string    `json:"state"`
	StateReason string    `json:"stateReason"`
	IsDraft     bool      `json:"isDraft"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Repository  struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	TimelineItems struct {
		Nodes []rawEvent `json:"nodes"`
	} `json:"timelineItems"`
	Reviews struct {
		Nodes []rawEvent `json:"nodes"`
	} `json:"reviews"` // PR only
	HeadRefName    string `json:"headRefName"` // PR only
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"` // PR only. null if the fork was deleted
}

// key returns the same value as the Key of the Item built by convertItem.
func (raw rawItem) key() string {
	return itemKey(stripControl(raw.Repository.NameWithOwner), raw.Number)
}

type rawEvent struct {
	Typename    string     `json:"__typename"`
	ID          string     `json:"id"`
	CreatedAt   time.Time  `json:"createdAt"`
	SubmittedAt *time.Time `json:"submittedAt"`
	State       string     `json:"state"`
	Body        string     `json:"body"`
	Author      *rawActor  `json:"author"`
	Actor       *rawActor  `json:"actor"`
	Comments    *struct {
		TotalCount int                `json:"totalCount"`
		Nodes      []rawReviewComment `json:"nodes"`
	} `json:"comments"`
	Commit *struct {
		OID           string    `json:"oid"`
		CommittedDate time.Time `json:"committedDate"`
		Author        *struct {
			Name string    `json:"name"`
			User *rawActor `json:"user"`
		} `json:"author"`
	} `json:"commit"`
	RequestedReviewer *struct {
		Login string `json:"login"`
		Name  string `json:"name"` // for a Team
	} `json:"requestedReviewer"`
	Assignee *rawActor `json:"assignee"`
	Source   *rawRef   `json:"source"` // the referencing item of a CrossReferencedEvent
}

type rawRef struct {
	Typename   string `json:"__typename"`
	Number     int    `json:"number"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type rawReviewComment struct {
	ReplyTo *struct{} `json:"replyTo"`
}

// buildResult turns the search results into a SearchResult with duplicates across conditions
// removed. partialErrors are the messages for when part of the results could not be fetched.
func buildResult(viewer string, conns []namedConnection, partialErrors []string) SearchResult {
	result := SearchResult{Viewer: viewer, PartialErrors: uniqueMessages(partialErrors)}
	seenKeys := map[string]bool{}
	for _, c := range conns {
		if c.conn.IssueCount > MaxSearchHits {
			result.Truncated = true
		}
		for _, raw := range c.conn.Nodes {
			key := raw.key()
			if seenKeys[key] {
				continue
			}
			item, ok := convertItem(raw)
			if !ok {
				continue
			}
			seenKeys[key] = true
			result.Items = append(result.Items, item)
		}
	}
	slices.SortStableFunc(result.Items, func(a, b Item) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return result
}

// uniqueMessages removes duplicates from msgs, keeping the order of first appearance.
// This is needed because when there are several nodes without permission, the same message is
// returned once per node.
func uniqueMessages(msgs []string) []string {
	var unique []string
	for _, msg := range msgs {
		if !slices.Contains(unique, msg) {
			unique = append(unique, msg)
		}
	}
	return unique
}

// buildOpenPullRequests turns the search results for open PRs into a list. page.Search must not
// be null. page.Viewer is the viewer's login, used to decide whether the viewer is assigned.
// partialErrors are the messages from the errors of the response.
func buildOpenPullRequests(page *openPullRequestsPage, includeTeamReviews bool, partialErrors []string) *OpenPullRequests {
	prs := &OpenPullRequests{TotalCount: page.Search.IssueCount, PartialErrors: uniqueMessages(partialErrors)}
	for _, raw := range page.Search.Nodes {
		item, ok := convertItem(raw.rawItem)
		if !ok {
			prs.NumUnreadable++
			continue
		}
		prs.Items = append(prs.Items, OpenPullRequest{
			Item:           item,
			Involvement:    involvementOf(raw, page.Viewer.Login, includeTeamReviews),
			HasHumanReview: hasHumanReview(raw),
		})
	}
	// Re-sort instead of relying on the search's sort:updated-desc, because the update time in the
	// search index can differ from updatedAt in the response. If they differ, the times shown on
	// the rows end up out of order.
	slices.SortStableFunc(prs.Items, func(a, b OpenPullRequest) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return prs
}

// involvementOf returns why an open PR is in the list, as the first Involvement that applies in
// the order of its definition. If none applies, it returns InvolvementUnknown.
//
// It checks the kind of requested reviewer in viewerLatestReviewRequest because the documentation
// does not say whether requests via a team also appear in this field; if they do, the PR would
// show as requested even under the default setting, which is limited to requests to the viewer
// personally. In case they do not, requests to a team are also looked for in reviewRequests.
func involvementOf(raw rawOpenPullRequest, viewer string, includeTeamReviews bool) Involvement {
	isAssigned := slices.ContainsFunc(raw.Assignees.Nodes, func(a rawActor) bool { return a.Login == viewer })
	hasReviewed := raw.ViewerLatestReview != nil && raw.ViewerLatestReview.State != "PENDING"
	hasTeamRequest := raw.ViewerLatestReviewRequest.isToTeam() ||
		slices.ContainsFunc(raw.ReviewRequests.Nodes, func(r rawReviewRequest) bool { return r.isToTeam() })
	switch {
	case raw.ViewerDidAuthor:
		return InvolvementAuthor
	case raw.ViewerLatestReviewRequest != nil && !raw.ViewerLatestReviewRequest.isToTeam():
		return InvolvementReviewRequested
	case isAssigned:
		return InvolvementAssigned
	case hasReviewed:
		return InvolvementReviewed
	case includeTeamReviews && hasTeamRequest:
		return InvolvementTeamReviewRequested
	}
	return InvolvementUnknown
}

// hasHumanReview reports whether a person other than the PR's author has at least one submitted
// review.
//
// Reviews by the author are excluded because when the author comments on their own PR's diff, it
// is recorded as a review, and the PR would count as reviewed even though nobody has looked at it.
// Bots are excluded because in repositories where a bot reviews automatically, every team review
// request would count as reviewed.
func hasHumanReview(raw rawOpenPullRequest) bool {
	return slices.ContainsFunc(raw.LatestReviews.Nodes, func(r rawLatestReview) bool {
		isByAuthor := r.Author != nil && raw.Author != nil && r.Author.Login == raw.Author.Login
		return r.State != "PENDING" && !r.Author.isBot() && !isByAuthor
	})
}

// convertItem turns one search result into an Item. For anything other than a PR / issue (such
// as a node that is empty due to insufficient permission), it returns ok=false.
func convertItem(raw rawItem) (Item, bool) {
	var kind Kind
	switch raw.Typename {
	case "PullRequest":
		kind = KindPullRequest
	case "Issue":
		kind = KindIssue
	default:
		return Item{}, false
	}

	item := Item{
		Kind:        kind,
		Repo:        stripControl(raw.Repository.NameWithOwner),
		Number:      raw.Number,
		Title:       stripControl(raw.Title),
		URL:         raw.URL,
		State:       raw.State,
		StateReason: raw.StateReason,
		IsDraft:     raw.IsDraft,
		UpdatedAt:   raw.UpdatedAt,
		headRef:     raw.HeadRefName,
	}
	if raw.HeadRepository != nil {
		item.headRepo = raw.HeadRepository.NameWithOwner
	}
	for _, re := range slices.Concat(raw.TimelineItems.Nodes, raw.Reviews.Nodes) {
		if ev, ok := convertEvent(re); ok {
			ev.Actor, ev.Target = stripControl(ev.Actor), stripControl(ev.Target)
			item.Events = append(item.Events, ev)
		}
	}
	sortByTime(item.Events)
	item.Events = dropClosedByMerge(item.Events)
	return item, true
}

// sortByTime sorts events from oldest to newest. Events with the same time keep their original
// order.
func sortByTime(events []Event) {
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
}

// closedByMergeWindow is the window within which a ClosedEvent recorded after a MergedEvent is
// treated as part of the merge.
// GitHub sometimes records the ClosedEvent 1 second after the MergedEvent.
// Times have a resolution of one second, so it is set to 5 seconds to leave margin over the
// observed 1-second gap.
// A merged PR cannot be reopened and no other close can happen after the merge, so widening the
// window never removes a closed event that should be kept.
const closedByMergeWindow = 5 * time.Second

// dropClosedByMerge removes the ClosedEvent that GitHub records at the same time as or right
// after the MergedEvent when a PR is merged.
// Showing "closed" as well would read as if the PR had been closed separately from the merge.
// It matches by time instead of looking for "the closed right after merged" in the order, because
// the order of two events with the same time is not defined.
// It does not remove every closed event of a merged PR, so that the closed events from times the
// PR was closed and reopened before the merge are kept.
func dropClosedByMerge(events []Event) []Event {
	var mergedAts []time.Time
	for _, ev := range events {
		if ev.Type == EventMerged {
			mergedAts = append(mergedAts, ev.At)
		}
	}
	return slices.DeleteFunc(events, func(ev Event) bool {
		return ev.Type == EventClosed && slices.ContainsFunc(mergedAts, func(mergedAt time.Time) bool {
			sinceMerge := ev.At.Sub(mergedAt)
			return sinceMerge >= 0 && sinceMerge <= closedByMergeWindow
		})
	})
}

// actorEventTypes maps the GraphQL event types that have no fields to read other than the actor
// and the time to their EventType.
var actorEventTypes = map[string]EventType{
	"MergedEvent":             EventMerged,
	"ClosedEvent":             EventClosed,
	"ReopenedEvent":           EventReopened,
	"ReadyForReviewEvent":     EventReadyForReview,
	"ConvertToDraftEvent":     EventConvertedToDraft,
	"HeadRefForcePushedEvent": EventForcePushed,
}

func convertEvent(raw rawEvent) (Event, bool) {
	if t, ok := actorEventTypes[raw.Typename]; ok {
		return actorEvent(t, raw), true
	}
	switch raw.Typename {
	case "IssueComment":
		return Event{ID: raw.ID, Type: EventCommented, Actor: loginOrGhost(raw.Author), IsActorBot: raw.Author.isBot(), At: raw.CreatedAt}, true
	case "PullRequestReview":
		// A review that has not been submitted yet (PENDING) has a null submittedAt.
		// Other people's PENDING reviews are not visible through the API, and there is no point in
		// showing the viewer's own draft as an "update".
		if raw.SubmittedAt == nil {
			return Event{}, false
		}
		return Event{ID: raw.ID, Type: reviewEventType(raw), Actor: loginOrGhost(raw.Author), IsActorBot: raw.Author.isBot(), At: *raw.SubmittedAt}, true
	case "PullRequestCommit":
		if raw.Commit == nil {
			return Event{}, false
		}
		actor := commitActor(raw)
		return Event{ID: raw.Commit.OID, Type: EventCommitted, Actor: actor, IsActorBot: isBotCommitAuthor(actor), At: raw.Commit.CommittedDate}, true
	case "ReviewRequestedEvent":
		ev := actorEvent(EventReviewRequested, raw)
		if r := raw.RequestedReviewer; r != nil {
			ev.Target = cmp.Or(r.Login, r.Name)
		}
		return ev, true
	case "AssignedEvent":
		ev := actorEvent(EventAssigned, raw)
		if raw.Assignee != nil {
			ev.Target = raw.Assignee.Login
		}
		return ev, true
	case "CrossReferencedEvent":
		ev := actorEvent(EventReferenced, raw)
		ev.Source = convertRef(raw.Source)
		return ev, true
	}
	return Event{}, false
}

// convertRef turns a referencing item into a Ref. For anything other than a PR / issue (such as a
// node that is empty due to insufficient permission), it returns nil.
func convertRef(raw *rawRef) *Ref {
	if raw == nil {
		return nil
	}
	ref := &Ref{Repo: stripControl(raw.Repository.NameWithOwner), Number: raw.Number}
	switch raw.Typename {
	case "PullRequest":
		ref.Kind = KindPullRequest
	case "Issue":
		ref.Kind = KindIssue
	default:
		return nil
	}
	return ref
}

func reviewEventType(raw rawEvent) EventType {
	switch raw.State {
	case "APPROVED":
		return EventApproved
	case "CHANGES_REQUESTED":
		return EventChangesRequested
	}
	if isReplyOnly(raw) {
		return EventReplied
	}
	return EventReviewed
}

// isReplyOnly reports whether a review has no body and all of its comments are replies to
// existing threads. A review with a new thread or a body also appears as a review on GitHub's
// pages, so it is not treated as a reply.
func isReplyOnly(raw rawEvent) bool {
	c := raw.Comments
	if raw.Body != "" || c == nil || c.TotalCount == 0 || c.TotalCount > len(c.Nodes) {
		return false
	}
	return !slices.ContainsFunc(c.Nodes, func(n rawReviewComment) bool { return n.ReplyTo == nil })
}

func actorEvent(t EventType, raw rawEvent) Event {
	return Event{ID: raw.ID, Type: t, Actor: loginOrGhost(raw.Actor), IsActorBot: raw.Actor.isBot(), At: raw.CreatedAt}
}

// isBotCommitAuthor reports whether the actor of a commit is a bot.
// It does not tell them apart by __typename because a commit's author.user is limited to the User
// type, so for a bot's commit it is null and only the git author name (such as dependabot[bot])
// remains. Anyone can set any author name, but hardly any person has one ending in [bot].
func isBotCommitAuthor(actor string) bool {
	return strings.HasSuffix(actor, "[bot]")
}

// commitActor uses the git author name when there is no login, so that it is clear whose commit
// it is even if the commit is not linked to a GitHub user (for example, the email address is not
// registered).
func commitActor(raw rawEvent) string {
	a := raw.Commit.Author
	if a == nil {
		return ghostLogin
	}
	return cmp.Or(loginOf(a.User), a.Name, ghostLogin)
}

func loginOrGhost(a *rawActor) string {
	return cmp.Or(loginOf(a), ghostLogin)
}

// loginOf returns the login of a, or an empty string if a is nil.
func loginOf(a *rawActor) string {
	if a == nil {
		return ""
	}
	return a.Login
}

// stripControl removes C0 / C1 control characters and DEL. They are removed when the data is
// read in rather than when it is rendered, so that none slip through in either output, the TUI
// or -dump.
// Tabs and newlines are replaced with a space instead of being removed. Removing them would join
// the words on either side.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}
