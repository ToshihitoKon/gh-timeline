package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
)

func TestModel_ViewKeepsHyperlinks(t *testing.T) {
	item := newItem(7, 1)
	item.URL = itemURL
	m := applyFetch(newReadyModel(fakeFetcher{}), item)
	// OSC 8 reaches the terminal intact even after passing through viewport and lipgloss
	if view := m.View(); !strings.Contains(view, ansi.SetHyperlink(itemURL)) {
		t.Errorf("view has no hyperlink to %s:\n%q", itemURL, view)
	}
}

type fakeFetcher struct {
	result github.SearchResult
	err    error
	// openPullRequests and openPullRequestsErr are the result of fetching the list. If both are
	// nil, an empty list is returned.
	openPullRequests    *github.OpenPullRequests
	openPullRequestsErr error
}

func (f fakeFetcher) Search(context.Context, time.Time) (github.SearchResult, error) {
	return f.result, f.err
}

func (f fakeFetcher) OpenPullRequests(context.Context) (*github.OpenPullRequests, error) {
	if f.openPullRequests == nil && f.openPullRequestsErr == nil {
		return &github.OpenPullRequests{}, nil
	}
	return f.openPullRequests, f.openPullRequestsErr
}

// runCmd runs a tea.Cmd and returns the Msg it produced. For Cmds combined with tea.Batch, it
// runs each one and returns their Msgs in order.
func runCmd(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("cmd is nil")
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var msgs []tea.Msg
	for _, c := range batch {
		msgs = append(msgs, runCmd(t, c)...)
	}
	return msgs
}

// deliverCmd runs cmd and feeds the Msg it produced into m. It does not run the Cmd returned by
// Update.
func deliverCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	for _, msg := range runCmd(t, cmd) {
		next, _ := m.Update(msg)
		m = next.(Model)
	}
	return m
}

func newReadyModel(f Fetcher) Model {
	return newReadyModelWithHeight(f, 20)
}

func newReadyModelWithHeight(f Fetcher, height int) Model {
	m := NewModel(f, timeline.NewTracker(time.Now().Add(-time.Hour)), 5*time.Minute, false)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
	return next.(Model)
}

func TestModel_FetchAppendsBatchOnlyWhenUpdated(t *testing.T) {
	item := newItem(7, 1)
	m := newReadyModel(fakeFetcher{result: github.SearchResult{Viewer: "me", Items: []github.Item{item}}})

	next, cmd := m.Update(pollTickMsg{seq: 0})
	m = next.(Model)
	if !m.isFetching {
		t.Fatal("isFetching = false after poll tick")
	}
	m = deliverCmd(t, m, cmd)
	if len(m.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(m.batches))
	}

	// Even if the same result comes back again, nothing is added, not even a separator line
	m = applyFetch(m, item)
	if len(m.batches) != 1 {
		t.Errorf("batches = %d, want still 1", len(m.batches))
	}
}

func TestModel_FirstFetchWithNoUpdatesReplacesLoading(t *testing.T) {
	m := newReadyModel(fakeFetcher{result: github.SearchResult{Viewer: "me"}})
	if !strings.Contains(m.View(), "Loading...") {
		t.Fatalf("view before fetch does not show Loading...:\n%s", m.View())
	}

	next, cmd := m.Update(pollTickMsg{seq: 0})
	view := deliverCmd(t, next.(Model), cmd).View()

	if strings.Contains(view, "Loading...") {
		t.Errorf("view still shows Loading...:\n%s", view)
	}
	if !strings.Contains(view, "No updates since") {
		t.Errorf("view does not show No updates since:\n%s", view)
	}
}

func TestModel_FetchWithoutUpdatesKeepsContent(t *testing.T) {
	m := applyFetch(newReadyModel(fakeFetcher{}), newItem(1, 1))
	// Whether it re-rendered is checked by whether the viewport content gets replaced
	m.timelineView.SetContent("not re-rendered")

	m = applyFetch(m)
	if got := m.timelineView.View(); !strings.Contains(got, "not re-rendered") {
		t.Errorf("timeline re-rendered after a fetch with no updates:\n%s", got)
	}

	m = applyFetch(m, newItem(2, 1))
	if got := m.timelineView.View(); strings.Contains(got, "not re-rendered") {
		t.Errorf("timeline not re-rendered after a fetch with updates:\n%s", got)
	}
}

func TestModel_ScrollFollowsTopOrKeepsReadingPosition(t *testing.T) {
	m := newReadyModelWithHeight(fakeFetcher{}, chromeLines+3)
	m.batches = []timeline.Batch{batchAt(11, 40), batchAt(11, 45)}
	m.refreshTimeline()

	// While viewing the top, the view stays at the top even when content is appended
	m.batches = append(m.batches, batchAt(11, 50))
	m.refreshTimeline()
	if m.timelineView.YOffset != 0 {
		t.Errorf("YOffset = %d, want 0 while following the top", m.timelineView.YOffset)
	}

	// While reading older content, the offset is shifted so the same lines stay visible
	m.timelineView.SetYOffset(5)
	before := m.timelineView.View()
	m.batches = append(m.batches, batchAt(11, 55))
	m.refreshTimeline()
	if after := m.timelineView.View(); after != before {
		t.Errorf("visible lines changed while reading older updates:\nbefore\n%s\nafter\n%s", before, after)
	}
}

func TestModel_StalePollTickIgnoredAfterManualRefresh(t *testing.T) {
	m := newReadyModel(fakeFetcher{})
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(Model)
	if !m.isFetching {
		t.Fatal("r did not start fetching")
	}
	// A tick scheduled before r arrives once during the fetch and once after it
	if _, tickCmd := m.Update(pollTickMsg{seq: 0}); tickCmd != nil {
		t.Error("stale poll tick started another fetch while fetching")
	}
	m = deliverCmd(t, m, cmd)
	if _, tickCmd := m.Update(pollTickMsg{seq: 0}); tickCmd != nil {
		t.Error("stale poll tick started another fetch after the refresh finished")
	}
}

// newItem creates a PR for the search results, commented on by alice the given number of minutes
// ago. Tracker treats a different number as a different PR, so it is always a new update.
func newItem(number int, minutesAgo int) github.Item {
	at := time.Now().Add(-time.Duration(minutesAgo) * time.Minute)
	item := entry().Item
	item.Number = number
	item.UpdatedAt = at
	item.Events = []github.Event{{Type: github.EventCommented, Actor: "alice", At: at}}
	return item
}

// deliverFetch feeds the Model a fetch started at startedAt that returned result and err, and
// also returns the Cmd returned by Update.
func deliverFetch(m Model, startedAt time.Time, result github.SearchResult, err error) (Model, tea.Cmd) {
	m.isFetching = true
	next, cmd := m.Update(fetchedMsg{poll: m.tracker.StartPoll(startedAt), result: result, err: err})
	return next.(Model), cmd
}

// applyResult feeds the Model a successful fetch that returned result.
func applyResult(m Model, result github.SearchResult) Model {
	m, _ = deliverFetch(m, time.Now(), result, nil)
	return m
}

// applyFetch feeds the Model a successful fetch that returned items.
func applyFetch(m Model, items ...github.Item) Model {
	return applyResult(m, github.SearchResult{Viewer: "me", Items: items})
}

// failFetch feeds the Model a failed fetch.
func failFetch(m Model) Model {
	m, _ = deliverFetch(m, time.Now(), github.SearchResult{}, errors.New("boom"))
	return m
}

var spaceKey = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}

func TestModel_FirstFetchIsRead(t *testing.T) {
	m := applyFetch(newReadyModel(fakeFetcher{}), newItem(1, 1))
	if m.readBatchCount != 1 {
		t.Errorf("readBatchCount = %d, want 1", m.readBatchCount)
	}
}

func TestModel_FirstFetchErrorThenSuccessIsRead(t *testing.T) {
	m := failFetch(newReadyModel(fakeFetcher{}))
	m = applyFetch(m, newItem(1, 1))
	if m.readBatchCount != 1 {
		t.Errorf("readBatchCount = %d, want 1", m.readBatchCount)
	}
}

func TestModel_ResizeAfterFailedFirstFetchStillShowsLoading(t *testing.T) {
	m := failFetch(newReadyModel(fakeFetcher{}))
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	view := next.(Model).View()
	if strings.Contains(view, "No updates since") || !strings.Contains(view, "Loading...") {
		t.Errorf("view after a failed first fetch claims nothing was found:\n%s", view)
	}
}

func TestModel_PartialErrorsShowInFooterWithResults(t *testing.T) {
	m := applyResult(newReadyModel(fakeFetcher{}), github.SearchResult{
		Viewer:        "me",
		Items:         []github.Item{newItem(1, 1)},
		PartialErrors: []string{"Resource protected by\norganization SAML enforcement."},
	})
	if len(m.batches) != 1 {
		t.Errorf("batches = %d, want 1 (results kept despite partial errors)", len(m.batches))
	}
	if footer := ansi.Strip(m.footer()); !strings.HasPrefix(footer, "some results are missing: Resource protected by organization SAML enforcement.") {
		t.Errorf("footer = %q, want the partial error on one line", footer)
	}

	// The warning is cleared once the next fetch has no errors
	m = applyFetch(m)
	if footer := ansi.Strip(m.footer()); strings.Contains(footer, "missing") {
		t.Errorf("footer = %q, want no warning after a clean fetch", footer)
	}
}

func TestModel_TruncatedWarningShowsInFooter(t *testing.T) {
	m := applyResult(newReadyModel(fakeFetcher{}), github.SearchResult{Viewer: "me", Truncated: true})
	want := fmt.Sprintf("some results were truncated: over %d hits", github.MaxSearchHits)
	if footer := ansi.Strip(m.footer()); !strings.HasPrefix(footer, want) {
		t.Errorf("footer = %q, want it to start with %q", footer, want)
	}
}

func TestModel_LaterFetchIsUnreadUntilSpace(t *testing.T) {
	m := applyFetch(newReadyModel(fakeFetcher{})) // no updates on the first fetch
	m = applyFetch(m, newItem(1, 1))
	if m.readBatchCount != 0 {
		t.Fatalf("readBatchCount = %d, want 0 before space", m.readBatchCount)
	}
	if top := ansi.Strip(m.timelineView.View()); !strings.HasPrefix(top, "▐ --- ") {
		t.Errorf("top line not marked unread:\n%s", top)
	}

	next, _ := m.Update(spaceKey)
	m = next.(Model)
	if m.readBatchCount != 1 {
		t.Errorf("readBatchCount = %d, want 1 after space", m.readBatchCount)
	}
	if top := ansi.Strip(m.timelineView.View()); !strings.HasPrefix(top, "  --- ") {
		t.Errorf("top line still marked unread after space:\n%s", top)
	}
}

func TestModel_SpaceKeepsScrollPosition(t *testing.T) {
	m := newReadyModelWithHeight(fakeFetcher{}, chromeLines+3)
	m.batches = []timeline.Batch{batchAt(11, 40), batchAt(11, 45), batchAt(11, 50)}
	m.refreshTimeline()
	m.timelineView.SetYOffset(2)

	next, _ := m.Update(spaceKey)
	m = next.(Model)
	if m.timelineView.YOffset != 2 {
		t.Errorf("YOffset = %d, want 2 (space must not scroll)", m.timelineView.YOffset)
	}
}

func TestModel_SpaceWithNoBatches(t *testing.T) {
	next, cmd := newReadyModel(fakeFetcher{}).Update(spaceKey)
	if m := next.(Model); m.readBatchCount != 0 || cmd != nil {
		t.Errorf("readBatchCount = %d, cmd = %v; want 0, nil", m.readBatchCount, cmd)
	}
}

func TestModel_FooterShowsMarkRead(t *testing.T) {
	if got := ansi.Strip(newReadyModel(fakeFetcher{}).footer()); !strings.Contains(got, "space: mark read") {
		t.Errorf("footer = %q, want it to mention space: mark read", got)
	}
}

func TestModel_FetchErrorKeepsLastSuccessfulCheckTime(t *testing.T) {
	m, _ := deliverFetch(newReadyModel(fakeFetcher{}), time.Date(2026, 11, 20, 11, 45, 0, 0, time.Local), github.SearchResult{Viewer: "me"}, nil)
	m, _ = deliverFetch(m, time.Date(2026, 11, 20, 11, 50, 0, 0, time.Local), github.SearchResult{}, errors.New("boom"))
	if got := ansi.Strip(m.statusLine()); !strings.HasPrefix(got, "checked 11:45 · next ") {
		t.Errorf("status line = %q, want the time of the last successful check", got)
	}
}

func TestModel_FirstFetchErrorShowsOnlyNextPoll(t *testing.T) {
	m := failFetch(newReadyModel(fakeFetcher{}))
	if got := ansi.Strip(m.statusLine()); strings.Contains(got, "checked") || !strings.HasPrefix(got, "next ") {
		t.Errorf("status line = %q, want only the next poll before any successful check", got)
	}
}

func TestModel_ViewTruncatesTitleToWidth(t *testing.T) {
	next, _ := newReadyModel(fakeFetcher{}).Update(tea.WindowSizeMsg{Width: 10, Height: 20})
	title := strings.Split(next.(Model).View(), "\n")[0]
	if w := ansi.StringWidth(title); w > 10 {
		t.Errorf("title %q width = %d, want <= 10", ansi.Strip(title), w)
	}
}

func TestModel_FetchErrorShownInFooter(t *testing.T) {
	m, cmd := deliverFetch(newReadyModel(fakeFetcher{}), time.Now(), github.SearchResult{}, errors.New("gh api: exit status 1:\nHTTP 401"))
	if cmd == nil {
		t.Error("next poll not scheduled after error")
	}
	if got := ansi.Strip(m.footer()); !strings.Contains(got, "error: gh api: exit status 1: HTTP 401") {
		t.Errorf("footer = %q, want single-line error", got)
	}
	// Even when truncated on an 80-column terminal, the error text stays readable instead of
	// being pushed out by the key hints
	if got := ansi.Strip(truncate(m.footer(), m.timelineView.Width)); !strings.Contains(got, "error: gh api: exit status 1: HTTP 401") {
		t.Errorf("footer at width %d = %q, want the error text to survive truncation", m.timelineView.Width, got)
	}
}

var tabKey = tea.KeyMsg{Type: tea.KeyTab}

func press(m Model, key tea.KeyMsg) Model {
	next, _ := m.Update(key)
	return next.(Model)
}

// deliverOpenPullRequests feeds the Model a list fetch started at startedAt that returned prs and
// err.
func deliverOpenPullRequests(m Model, startedAt time.Time, prs *github.OpenPullRequests, err error) Model {
	m.openPullRequests.isFetching = true
	next, _ := m.Update(openPullRequestsFetchedMsg{startedAt: startedAt, prs: prs, err: err})
	return next.(Model)
}

// applyOpenPullRequests feeds the Model a successful list fetch that returned a list containing
// only items.
func applyOpenPullRequests(m Model, items ...github.OpenPullRequest) Model {
	prs := openPullRequestsOf(items...)
	return deliverOpenPullRequests(m, time.Now(), &prs, nil)
}

func TestModel_TTogglesTabs(t *testing.T) {
	m := applyOpenPullRequests(applyFetch(newReadyModel(fakeFetcher{})), openPR(9, "Listed", time.Now()))

	m = press(m, tabKey)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "o/r PR#9 Listed") {
		t.Errorf("view after t does not list the open pull request:\n%s", view)
	}
	m = press(m, tabKey)
	if view := ansi.Strip(m.View()); strings.Contains(view, "PR#9") || !strings.Contains(view, "No updates since") {
		t.Errorf("view after t twice is not the timeline:\n%s", view)
	}
}

// viewLineRaw returns line i of View with its colors kept.
func viewLineRaw(m Model, i int) string {
	return strings.Split(m.View(), "\n")[i]
}

// viewLine returns line i of View with its colors removed.
func viewLine(m Model, i int) string {
	return ansi.Strip(viewLineRaw(m, i))
}

func TestModel_TabLineShowsTabsAndOpenPullRequestCount(t *testing.T) {
	m := newReadyModel(fakeFetcher{})
	if got, want := viewLine(m, 1), " timeline │ open PRs "; got != want {
		t.Errorf("tab line before fetching = %q, want %q", got, want)
	}
	m = deliverOpenPullRequests(m, time.Now(), &github.OpenPullRequests{TotalCount: 54}, nil)
	if got, want := viewLine(m, 1), " timeline │ open PRs (54) "; got != want {
		t.Errorf("tab line = %q, want %q", got, want)
	}
}

var compressKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}}

// finishedItem is newItem in state state, such as MERGED.
func finishedItem(number int, minutesAgo int, state string) github.Item {
	item := newItem(number, minutesAgo)
	item.State = state
	return item
}

func TestModel_CompressHidesFinishedItemsInTimeline(t *testing.T) {
	m := applyFetch(newReadyModel(fakeFetcher{}), newItem(1, 3), newItem(2, 3))
	// PR #1 was merged after it first appeared, and PR #3 was closed
	m = applyFetch(m, finishedItem(1, 1, "MERGED"), finishedItem(3, 1, "CLOSED"))

	m = press(m, compressKey)
	view := ansi.Strip(m.View())
	if strings.Contains(view, "PR#1") || strings.Contains(view, "PR#3") || !strings.Contains(view, "PR#2") {
		t.Errorf("compressed view should show only PR#2:\n%s", view)
	}
	if got := viewLine(m, 1); !strings.HasSuffix(got, "  compressed") {
		t.Errorf("tab line = %q, want it to show compressed", got)
	}

	m = press(m, compressKey)
	view = ansi.Strip(m.View())
	if !strings.Contains(view, "PR#1") || !strings.Contains(view, "PR#3") || strings.Contains(viewLine(m, 1), "compressed") {
		t.Errorf("view after c twice should show everything again:\n%s", view)
	}
}

func TestModel_CompressWithOnlyFinishedItems(t *testing.T) {
	m := applyFetch(newReadyModel(fakeFetcher{}), finishedItem(1, 1, "MERGED"))
	m = press(m, compressKey)
	if view := ansi.Strip(m.View()); !strings.Contains(view, allHiddenText) {
		t.Errorf("view does not explain that everything is hidden:\n%s", view)
	}
}

func TestModel_CompressAppliesToLaterFetches(t *testing.T) {
	m := press(applyFetch(newReadyModel(fakeFetcher{}), newItem(1, 3)), compressKey)
	m = applyFetch(m, finishedItem(1, 1, "MERGED"))
	if view := ansi.Strip(m.View()); strings.Contains(view, "PR#1") {
		t.Errorf("PR merged in a later fetch is still shown:\n%s", view)
	}
}

func TestModel_CompressMovesToTop(t *testing.T) {
	m := newReadyModelWithHeight(fakeFetcher{}, chromeLines+3)
	m.batches = []timeline.Batch{batchAt(11, 40), batchAt(11, 45), batchAt(11, 50)}
	m.refreshTimeline()
	m.timelineView.SetYOffset(5)

	m = press(m, compressKey)
	if m.timelineView.YOffset != 0 {
		t.Errorf("YOffset = %d, want 0 after toggling compress mode", m.timelineView.YOffset)
	}
}

func TestModel_CompressShowsOnlyPullRequestsAwaitingReview(t *testing.T) {
	m := applyOpenPullRequests(newReadyModel(fakeFetcher{}),
		openPR(9, "Mine", time.Now()),
		involvedPR(8, time.Now(), github.InvolvementReviewRequested),
	)
	// Toggled on the timeline tab, so the list is drawn when switching to it
	m = press(press(m, compressKey), tabKey)
	view := ansi.Strip(m.View())
	if strings.Contains(view, "PR#9") || !strings.Contains(view, "PR#8") {
		t.Errorf("compressed list should show only PR#8:\n%s", view)
	}

	m = press(m, compressKey)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "PR#9") {
		t.Errorf("list after c twice should show PR#9 again:\n%s", view)
	}
}

func TestModel_TabLineReversesActiveTab(t *testing.T) {
	useANSI256(t)
	m := newReadyModel(fakeFetcher{})
	if got, want := viewLineRaw(m, 1), activeTabStyle.Render(" timeline "); !strings.HasPrefix(got, want) {
		t.Errorf("tab line = %q, want it to start with the reversed %q", got, want)
	}
	if got, want := viewLineRaw(press(m, tabKey), 1), activeTabStyle.Render(" open PRs "); !strings.HasSuffix(got, want) {
		t.Errorf("tab line = %q, want it to end with the reversed %q", got, want)
	}
}

func TestModel_TitleLineRightAlignsStatus(t *testing.T) {
	m, _ := deliverFetch(newReadyModel(fakeFetcher{}), time.Date(2026, 11, 20, 11, 45, 0, 0, time.Local), github.SearchResult{Viewer: "me"}, nil)
	got := viewLine(m, 0)
	if !strings.HasPrefix(got, "gh-timeline — @me ") || !strings.HasSuffix(got, " every 5m0s") || !strings.Contains(got, "checked 11:45 · next ") {
		t.Errorf("title line = %q, want the title on the left and the status on the right", got)
	}
	if w := ansi.StringWidth(got); w != 80 {
		t.Errorf("title line width = %d, want 80 (the status right-aligned)", w)
	}
}

func TestModel_TitleLineDropsIntervalWhenLoginIsLong(t *testing.T) {
	login := strings.Repeat("a", 27)
	m, _ := deliverFetch(newReadyModel(fakeFetcher{}), time.Date(2026, 11, 20, 11, 45, 0, 0, time.Local), github.SearchResult{Viewer: login}, nil)
	got := viewLine(m, 0)
	// The next fetch time is shown untruncated, even at the cost of dropping the interval
	if !strings.Contains(got, "checked 11:45 · next ") || strings.Contains(got, "every") {
		t.Errorf("title line = %q, want the status without the interval", got)
	}
	if next := strings.Split(got, "next ")[1]; len(next) != len("11:50") {
		t.Errorf("title line = %q, want the whole next poll time", got)
	}
}

func TestModel_NarrowTitleLineKeepsTitle(t *testing.T) {
	m := applyResult(newReadyModel(fakeFetcher{}), github.SearchResult{Viewer: "me"})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 30, Height: 20})
	got := viewLine(next.(Model), 0)
	if !strings.HasPrefix(got, "gh-timeline — @me  checked") {
		t.Errorf("title line = %q, want the title kept and the status after two spaces", got)
	}
	if w := ansi.StringWidth(got); w > 30 {
		t.Errorf("title line width = %d, want <= 30", w)
	}
}

func TestModel_FooterPerTab(t *testing.T) {
	m := newReadyModel(fakeFetcher{})
	if got, want := ansi.Strip(m.footer()), "g/G: top/bottom  space: mark read  c: compress  tab: switch  r: refresh  q: quit"; got != want {
		t.Errorf("timeline footer = %q, want %q", got, want)
	}
	if got, want := ansi.Strip(press(m, tabKey).footer()), "g/G: top/bottom  c: compress  tab: switch  r: refresh  q: quit"; got != want {
		t.Errorf("open PRs footer = %q, want %q", got, want)
	}
	compressed := press(m, compressKey)
	if got, want := ansi.Strip(compressed.footer()), "g/G: top/bottom  space: mark read  c: show all  tab: switch  r: refresh  q: quit"; got != want {
		t.Errorf("compressed timeline footer = %q, want %q", got, want)
	}
	for _, footer := range []string{m.footer(), compressed.footer()} {
		if w := ansi.StringWidth(footer); w > 80 {
			t.Errorf("timeline footer %q width = %d, want <= 80", ansi.Strip(footer), w)
		}
	}
}

func TestModel_FooterSeparatesWarningLikeKeys(t *testing.T) {
	m := applyResult(newReadyModel(fakeFetcher{}), github.SearchResult{Viewer: "me", Truncated: true})
	want := fmt.Sprintf("some results were truncated: over %d hits  g/G: top/bottom", github.MaxSearchHits)
	if got := ansi.Strip(m.footer()); !strings.HasPrefix(got, want) {
		t.Errorf("footer = %q, want it to start with %q", got, want)
	}
}

func TestModel_OpenPullRequestsLoadingBeforeFirstFetch(t *testing.T) {
	// Even if the timeline fetch finishes first, it stays Loading... until the list fetch finishes
	m := press(applyFetch(newReadyModel(fakeFetcher{})), tabKey)
	if view := m.View(); !strings.Contains(view, "Loading...") {
		t.Errorf("open PRs tab before the first fetch does not show Loading...:\n%s", view)
	}
}

func TestModel_PollFetchesTimelineAndOpenPullRequests(t *testing.T) {
	f := fakeFetcher{result: github.SearchResult{Viewer: "me"}, openPullRequests: &github.OpenPullRequests{TotalCount: 3}}
	_, cmd := newReadyModel(f).Update(pollTickMsg{seq: 0})
	var hasTimeline, hasOpenPullRequests bool
	for _, msg := range runCmd(t, cmd) {
		switch msg.(type) {
		case fetchedMsg:
			hasTimeline = true
		case openPullRequestsFetchedMsg:
			hasOpenPullRequests = true
		}
	}
	if !hasTimeline || !hasOpenPullRequests {
		t.Errorf("poll fetched timeline = %v, open pull requests = %v; want both", hasTimeline, hasOpenPullRequests)
	}
}

// blockingFetcher does not return from fetching the list until release is closed.
type blockingFetcher struct {
	fakeFetcher
	release chan struct{}
}

func (f blockingFetcher) OpenPullRequests(ctx context.Context) (*github.OpenPullRequests, error) {
	<-f.release
	return f.fakeFetcher.OpenPullRequests(ctx)
}

func TestModel_TimelineDoesNotWaitForOpenPullRequests(t *testing.T) {
	f := blockingFetcher{fakeFetcher: fakeFetcher{result: github.SearchResult{Viewer: "me", Items: []github.Item{newItem(1, 1)}}}, release: make(chan struct{})}
	t.Cleanup(func() { close(f.release) })
	next, cmd := newReadyModel(f).Update(pollTickMsg{seq: 0})
	m := next.(Model)

	// If the implementation waited for the list fetch before returning, the test would hang here,
	// so running the Cmd is done entirely in a separate goroutine
	msgs := make(chan tea.Msg, 2)
	go func() {
		msg := cmd()
		batch, ok := msg.(tea.BatchMsg)
		if !ok {
			msgs <- msg
			return
		}
		for _, c := range batch {
			go func() { msgs <- c() }()
		}
	}()
	select {
	case msg := <-msgs:
		next, _ := m.Update(msg)
		m = next.(Model)
	case <-time.After(5 * time.Second):
		t.Fatal("no fetch returned while the open pull requests fetch is blocked")
	}
	if m.isFetching || len(m.batches) != 1 {
		t.Errorf("isFetching = %v, batches = %d; want the timeline updated without the list", m.isFetching, len(m.batches))
	}

	// A fetch made before the list fetch finishes (such as with the r key) does not fetch the list
	// again on top of it. The list fetch does not return until release, so instead of running the
	// Cmd, this checks that it is only the timeline fetch.
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if msg := cmd(); !isFetchedMsg(msg) {
		t.Errorf("r returned %T, want only the timeline fetch while the open pull requests fetch is running", msg)
	}
}

func isFetchedMsg(msg tea.Msg) bool {
	_, ok := msg.(fetchedMsg)
	return ok
}

func TestModel_OpenPullRequestsErrorStaysOutOfFooter(t *testing.T) {
	m := deliverOpenPullRequests(applyFetch(newReadyModel(fakeFetcher{})), time.Now(), nil, errors.New("boom"))
	if footer := ansi.Strip(m.footer()); strings.Contains(footer, "boom") {
		t.Errorf("footer = %q, want no open pull requests error", footer)
	}
	if view := ansi.Strip(press(m, tabKey).View()); !strings.Contains(view, "Open pull requests unavailable: boom") {
		t.Errorf("open PRs tab without a list does not say why it is unavailable:\n%s", view)
	}
}

func TestModel_OpenPullRequestsErrorKeepsPreviousList(t *testing.T) {
	fetchedAt := time.Date(2026, 11, 19, 23, 0, 0, 0, time.Local)
	listed := openPullRequestsOf(openPR(9, "Listed", time.Date(2026, 11, 19, 22, 0, 0, 0, time.Local)))
	m := deliverOpenPullRequests(applyFetch(newReadyModel(fakeFetcher{})), fetchedAt, &listed, nil)
	m = deliverOpenPullRequests(m, fetchedAt.Add(9*time.Hour), nil, errors.New("boom"))

	view := ansi.Strip(press(m, tabKey).View())
	for _, want := range []string{
		"1 open pull request · as of 11/19 23:00",
		"could not update: boom",
		// An update from the previous day is shown with its date so it is not read as a time today
		"  11/19 22:00  yours      o/r PR#9 Listed",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("open PRs tab after a failed update does not contain %q:\n%s", want, view)
		}
	}

	// Once the next fetch succeeds, the notice that the fetch failed is cleared
	m = applyOpenPullRequests(m, openPR(9, "Listed", time.Now()))
	if view := ansi.Strip(press(m, tabKey).View()); strings.Contains(view, "could not update") {
		t.Errorf("open PRs tab still says it could not update after a successful fetch:\n%s", view)
	}
}

func TestModel_StopsFetchingUnsupportedOpenPullRequests(t *testing.T) {
	unsupported := fmt.Errorf("%w: invalid type", github.ErrOpenPullRequestsUnsupported)
	m := deliverOpenPullRequests(applyFetch(newReadyModel(fakeFetcher{})), time.Now(), nil, unsupported)
	if view := ansi.Strip(press(m, tabKey).View()); !strings.Contains(view, "This GitHub host cannot search open pull requests.") {
		t.Errorf("open PRs tab does not say the host cannot search them:\n%s", view)
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	for _, msg := range runCmd(t, cmd) {
		if _, ok := msg.(openPullRequestsFetchedMsg); ok {
			t.Error("fetched open pull requests again although the host cannot search them")
		}
	}
}

func TestModel_ResizeRendersHiddenOpenPullRequestsOnSwitch(t *testing.T) {
	m := applyOpenPullRequests(applyFetch(newReadyModel(fakeFetcher{})), openPR(9, "Listed", time.Now()))
	m.openPullRequestsView.SetContent("not re-rendered")

	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = next.(Model)
	if got := m.openPullRequestsView.View(); !strings.Contains(got, "not re-rendered") {
		t.Errorf("hidden open PRs tab was re-rendered on resize:\n%s", got)
	}
	if got := ansi.Strip(press(m, tabKey).View()); !strings.Contains(got, "o/r PR#9 Listed") {
		t.Errorf("open PRs tab was not re-rendered when shown after a resize:\n%s", got)
	}
}

func TestModel_TabsKeepScrollPosition(t *testing.T) {
	m := newReadyModelWithHeight(fakeFetcher{}, chromeLines+3)
	m.batches = []timeline.Batch{batchAt(11, 40), batchAt(11, 45), batchAt(11, 50)}
	m.refreshTimeline()
	m.timelineView.SetYOffset(2)

	m = press(press(m, tabKey), tabKey)
	if m.timelineView.YOffset != 2 {
		t.Errorf("YOffset = %d, want 2 after switching tabs back and forth", m.timelineView.YOffset)
	}
}

func TestModel_TimelineKeepsReadingPositionWhileOnOtherTab(t *testing.T) {
	m := applyFetch(newReadyModelWithHeight(fakeFetcher{}, chromeLines+3))
	m.batches = []timeline.Batch{batchAt(11, 40), batchAt(11, 45)}
	m.readBatchCount = len(m.batches)
	m.refreshTimeline()
	m.timelineView.SetYOffset(5)
	before := m.timelineView.View()

	m = press(m, tabKey)
	m = applyFetch(m, newItem(1, 1))
	m = press(m, tabKey)
	if after := m.timelineView.View(); after != before {
		t.Errorf("visible lines changed while on the open PRs tab:\nbefore\n%s\nafter\n%s", before, after)
	}
}

func TestModel_SpaceIgnoredOnOpenPullRequestsTab(t *testing.T) {
	m := applyFetch(applyFetch(newReadyModel(fakeFetcher{})), newItem(1, 1))
	m = press(press(m, tabKey), spaceKey)
	if m.readBatchCount != 0 {
		t.Errorf("readBatchCount = %d, want 0 (space on the open PRs tab must not mark the timeline read)", m.readBatchCount)
	}
}

func TestModel_StatusLineWhileFetchingHasOneSpaceAfterSpinner(t *testing.T) {
	m := newReadyModel(fakeFetcher{})
	m.isFetching = true
	if got := ansi.Strip(m.statusLine()); got != "⣾ checking..." {
		t.Errorf("status line = %q, want %q", got, "⣾ checking...")
	}
}
