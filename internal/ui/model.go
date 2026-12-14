// Package ui provides the TUI built on bubbletea and the rendering of updates shared with -dump.
package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
)

// spinnerFrameInterval is the duration of one spinner frame (3fps, the same as cc-dashboard).
const spinnerFrameInterval = time.Second / 3

// chromeLines is the number of lines used outside the viewport (the title and status line, the
// tab line, and the footer).
const chromeLines = 3

type tab int

const (
	tabTimeline tab = iota
	tabOpenPullRequests
)

type pollTickMsg struct{ seq int }

type fetchedMsg struct {
	poll   timeline.Poll
	result github.SearchResult
	err    error
}

type openPullRequestsFetchedMsg struct {
	startedAt time.Time
	prs       *github.OpenPullRequests
	err       error
}

// Fetcher fetches the timeline and the list of open PRs. Tests replace it.
type Fetcher interface {
	timeline.Fetcher
	OpenPullRequests(ctx context.Context) (*github.OpenPullRequests, error)
}

// openPullRequestsState is the state of the open PR list tab.
type openPullRequestsState struct {
	// prs is the most recently fetched list, or nil if it has never been fetched. A failed round
	// keeps the previous one.
	prs       *github.OpenPullRequests
	checkedAt time.Time // start time of the round that fetched prs
	// lastTriedAt is the start time of the most recent fetch, and lastErr is that round's error
	// (nil if it succeeded).
	lastTriedAt time.Time
	lastErr     error
	isFetching  bool
	// isStale indicates that the terminal width changed while the tab was in the background, so
	// it must be redrawn before it is shown.
	isStale bool
}

// Model is the state of the whole TUI.
type Model struct {
	fetcher  Fetcher
	tracker  *timeline.Tracker
	interval time.Duration
	showURL  bool

	viewer  string
	batches []timeline.Batch
	// lastCheckedAt is the start time of the most recent successful fetch; zero means no fetch has
	// succeeded yet.
	lastCheckedAt time.Time
	nextPollAt    time.Time
	lastErr       error
	// missingResultsWarning and truncatedWarning are the warnings of the most recent successful
	// fetch, or empty strings if there are none.
	missingResultsWarning string
	truncatedWarning      string
	isFetching            bool

	// readBatchCount is how many batches, counted from the oldest, have been marked as read. The
	// only mark-as-read action is "up to the newest shown", so there is no need to keep a read flag
	// per Batch.
	readBatchCount int

	renderCache batchRenderCache

	openPullRequests openPullRequestsState

	activeTab tab

	// isCompressed reports whether compress mode is on: the timeline hides merged or closed PRs /
	// issues, and the open PR list shows only the PRs awaiting the viewer's review.
	isCompressed bool

	// pollSeq identifies the scheduled poll. Rescheduling invalidates ticks scheduled before it.
	// Fetching with the r key does not advance it, because ticks that arrive during the fetch are
	// dropped by isFetching, and ticks that arrive after it are dropped by the rescheduling after
	// the fetch.
	pollSeq int

	// Each tab has its own viewport. A single viewport that only remembers each tab's scroll
	// position is not used, because Batches added to the top of the timeline while the list is
	// shown would shift the remembered position.
	timelineView         viewport.Model
	openPullRequestsView viewport.Model
	spinner              spinner.Model
	ready                bool // the viewports are unusable until the first WindowSizeMsg arrives
}

// NewModel creates a Model. If showURL is true, a URL line is shown after each PR / issue header
// line.
func NewModel(fetcher Fetcher, tracker *timeline.Tracker, interval time.Duration, showURL bool) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.Spinner{Frames: spinner.Dot.Frames, FPS: spinnerFrameInterval}))
	return Model{fetcher: fetcher, tracker: tracker, interval: interval, showURL: showURL, spinner: sp}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { return pollTickMsg{seq: 0} }, m.spinner.Tick)
}

// startFetch starts the timeline search and the fetch of the open PR list. The search range is
// determined from tracker at the start, and tracker, including Apply, is touched only inside
// Update (the main goroutine).
//
// The two are not awaited together in one Cmd, so that a slow or failed list fetch does not hold
// up the timeline.
func (m *Model) startFetch(now time.Time) tea.Cmd {
	m.isFetching = true
	poll := m.tracker.StartPoll(now)
	fetcher := m.fetcher
	fetchTimeline := func() tea.Msg {
		result, err := poll.Fetch(fetcher, timeline.FetchTimeout)
		return fetchedMsg{poll: poll, result: result, err: err}
	}
	return tea.Batch(fetchTimeline, m.startOpenPullRequestsFetch(now))
}

// startOpenPullRequestsFetch starts fetching the list. It returns nil when it does not fetch.
//
// It does not overlap a previous fetch that has not finished yet, because a fetch with the r key
// can start while the list is still being fetched, once the timeline fetch has finished. Once
// GitHub is known not to accept the list search, it does not fetch, because refetching would not
// change anything.
func (m *Model) startOpenPullRequestsFetch(now time.Time) tea.Cmd {
	if m.openPullRequests.isFetching || errors.Is(m.openPullRequests.lastErr, github.ErrOpenPullRequestsUnsupported) {
		return nil
	}
	m.openPullRequests.isFetching = true
	fetcher := m.fetcher
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeline.FetchTimeout)
		defer cancel()
		prs, err := fetcher.OpenPullRequests(ctx)
		return openPullRequestsFetchedMsg{startedAt: now, prs: prs, err: err}
	}
}

// scheduleNextPoll schedules the next poll. Instead of a fixed-period tick, it is self-clocked,
// scheduling the next poll after the previous fetch finishes, so that polls do not pile up when a
// fetch takes long.
func (m *Model) scheduleNextPoll(now time.Time) tea.Cmd {
	m.pollSeq++
	seq := m.pollSeq
	m.nextPollAt = now.Add(m.interval)
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return pollTickMsg{seq: seq} })
}

// Inside Update, methods that modify m (startFetch, scheduleNextPoll) are not called in the same
// statement as m, as in return m, m.startFetch(...).
// The Go spec does not define whether the returned m is read before or after the method call.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		height := max(msg.Height-chromeLines, 1)
		if !m.ready {
			m.timelineView = viewport.New(msg.Width, height)
			m.openPullRequestsView = viewport.New(msg.Width, height)
			m.ready = true
		} else {
			for _, v := range []*viewport.Model{&m.timelineView, &m.openPullRequestsView} {
				v.Width = msg.Width
				v.Height = height
			}
		}
		m.refreshTimeline()
		// A list in the background is drawn when it is shown. The list has no width-independent
		// render cache like the timeline's, so when these messages arrive in a stream, as when
		// resizing by dragging, the unseen list would be redrawn in full every time.
		if m.activeTab == tabOpenPullRequests {
			m.refreshOpenPullRequests()
		} else {
			m.openPullRequests.isStale = true
		}
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "r":
			if m.isFetching {
				return m, nil
			}
			cmd := m.startFetch(time.Now())
			return m, cmd
		case "tab":
			if m.activeTab == tabOpenPullRequests {
				m.activeTab = tabTimeline
				return m, nil
			}
			m.activeTab = tabOpenPullRequests
			if m.openPullRequests.isStale {
				m.refreshOpenPullRequests()
			}
			return m, nil
		case " ":
			// The viewport binds space to scrolling down one page by default, so stop it here
			// without passing it to the viewport, even on the list tab.
			if m.activeTab == tabTimeline {
				m.readBatchCount = len(m.batches)
				m.refreshTimeline()
			}
			return m, nil
		case "c":
			m.toggleCompressed()
			return m, nil
		case "G", "end":
			m.activeView().GotoBottom()
			return m, nil
		case "g", "home":
			m.activeView().GotoTop()
			return m, nil
		}
		v := m.activeView()
		var cmd tea.Cmd
		*v, cmd = v.Update(msg)
		return m, cmd

	case pollTickMsg:
		if msg.seq != m.pollSeq || m.isFetching {
			return m, nil
		}
		cmd := m.startFetch(time.Now())
		return m, cmd

	case fetchedMsg:
		m.isFetching = false
		m.lastErr = msg.err
		if msg.err == nil {
			isFirstFetch := m.lastCheckedAt.IsZero()
			m.lastCheckedAt = msg.poll.StartedAt
			m.viewer = msg.result.Viewer
			m.missingResultsWarning = timeline.MissingResultsWarning(msg.result)
			m.truncatedWarning = timeline.TruncatedWarning(msg.result)
			// Advance the search range even on partial results. When the same PRs / issues fail to
			// be fetched every time, as with SAML SSO, holding the range back would make it keep
			// growing until it eventually hits the search result limit.
			batch := m.tracker.Apply(msg.poll, msg.result.Items)
			hasUpdates := len(batch.Entries) > 0
			if hasUpdates {
				m.batches = append(m.batches, batch)
			}
			if isFirstFetch {
				m.readBatchCount = len(m.batches)
			}
			// Redraw on the first fetch even without updates, because "Loading..." must be
			// replaced with "No updates since ...".
			if isFirstFetch || hasUpdates {
				m.refreshTimeline()
			}
		}
		cmd := m.scheduleNextPoll(time.Now())
		return m, cmd

	case openPullRequestsFetchedMsg:
		s := &m.openPullRequests
		s.isFetching = false
		s.lastTriedAt = msg.startedAt
		s.lastErr = msg.err
		if msg.err == nil {
			s.prs = msg.prs
			s.checkedAt = msg.startedAt
		}
		// Redraw even when the fetch failed, to show that it failed and to write times against the
		// new reference
		m.refreshOpenPullRequests()
		return m, nil

	case spinner.TickMsg:
		// The spinner appears only on the status line (built on every View call), so there is no
		// need to rebuild the viewport contents. The tick chain keeps running whether or not a
		// fetch is in progress, so that there is no need for a path to restart it.
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}
	return m, nil
}

// toggleCompressed switches compress mode and moves both tabs to the top. The reading position is
// not kept, because the line being read may be among the hidden ones.
func (m *Model) toggleCompressed() {
	m.isCompressed = !m.isCompressed
	if !m.ready {
		return
	}
	m.timelineView.SetContent(m.renderTimeline())
	m.timelineView.GotoTop()
	if m.activeTab == tabOpenPullRequests {
		m.refreshOpenPullRequests()
	} else {
		m.openPullRequests.isStale = true
	}
	m.openPullRequestsView.GotoTop()
}

// activeView returns the viewport of the tab being shown.
func (m *Model) activeView() *viewport.Model {
	if m.activeTab == tabOpenPullRequests {
		return &m.openPullRequestsView
	}
	return &m.timelineView
}

// refreshTimeline rebuilds the contents of the timeline viewport. If the top was being shown, it
// keeps following the top after new lines are added. While older entries are being read, it
// shifts the offset by the number of lines added at the top, so the line being read does not move
// on the screen.
//
// The difference in line count can be taken as the lines added at the top, because additions
// happen only at the top, and a change in terminal width does not change the line count, since
// lines are truncated rather than wrapped.
// In compress mode, a new Batch can also hide older entries, which makes the line being read
// shift by the hidden lines. Keeping it in place would require tracking which lines were hidden,
// so it is left as is.
func (m *Model) refreshTimeline() {
	if !m.ready {
		return
	}
	wasAtTop := m.timelineView.AtTop()
	prevLines := m.timelineView.TotalLineCount()
	prevOffset := m.timelineView.YOffset
	m.timelineView.SetContent(m.renderTimeline())
	if wasAtTop {
		m.timelineView.GotoTop()
		return
	}
	m.timelineView.SetYOffset(prevOffset + m.timelineView.TotalLineCount() - prevLines)
}

// refreshOpenPullRequests rebuilds the contents of the list viewport. The list is replaced
// entirely on every fetch, and the line being read cannot be tracked as in the timeline, so the
// scroll position is left as is.
func (m *Model) refreshOpenPullRequests() {
	if !m.ready {
		return
	}
	m.openPullRequestsView.SetContent(m.openPullRequestsContent())
	m.openPullRequests.isStale = false
}

// loadingText is the text shown in each tab until the first fetch finishes.
var loadingText = faintStyle.Render("Loading...")

func (m *Model) openPullRequestsContent() string {
	s := m.openPullRequests
	switch {
	case s.prs != nil:
		return renderOpenPullRequests(openPullRequestList{
			prs:            *s.prs,
			checkedAt:      s.checkedAt,
			now:            s.lastTriedAt,
			updateErr:      s.lastErr,
			isAwaitingOnly: m.isCompressed,
		}, m.renderOptions(m.openPullRequestsView.Width))
	case errors.Is(s.lastErr, github.ErrOpenPullRequestsUnsupported):
		return faintStyle.Render("This GitHub host cannot search open pull requests.")
	case s.lastErr != nil:
		return faintStyle.Render("Open pull requests unavailable: " + oneLine(s.lastErr.Error()))
	}
	return loadingText
}

func (m *Model) renderTimeline() string {
	if len(m.batches) == 0 {
		if m.lastCheckedAt.IsZero() {
			return loadingText
		}
		// The first successful fetch searches from the initial start point, even if earlier rounds
		// failed
		return faintStyle.Render(NoUpdatesText(m.tracker.FirstSince()))
	}
	var hiddenKeys map[string]bool
	if m.isCompressed {
		hiddenKeys = finishedItemKeys(m.batches)
	}
	content := m.renderCache.render(m.batches, m.readBatchCount, m.renderOptions(m.timelineView.Width), hiddenKeys)
	if content == "" {
		return faintStyle.Render(allHiddenText)
	}
	return content
}

// allHiddenText is shown in compress mode when every update is on a merged or closed PR / issue.
// It is kept within 80 columns, because the viewport truncates lines instead of wrapping them.
const allHiddenText = "Only merged or closed items were updated. Press c to show them."

// renderOptions returns the RenderOptions for drawing a TUI tab width columns wide.
func (m *Model) renderOptions(width int) RenderOptions {
	return RenderOptions{Viewer: m.viewer, Width: width, ShowURL: m.showURL, IsTUI: true}
}

func (m Model) View() string {
	if !m.ready {
		return "starting...\n"
	}
	viewer := "..."
	if m.viewer != "" {
		viewer = "@" + m.viewer
	}
	title := lipgloss.NewStyle().Bold(true).Render("gh-timeline — " + viewer)
	// Truncate the lines outside the viewport to the terminal width too, so that wrapping does not
	// throw off the viewport height calculation.
	width := m.timelineView.Width
	status := m.statusLine()
	if ansi.StringWidth(title)+titleStatusMinGap+ansi.StringWidth(status) > width {
		status = m.shortStatusLine()
	}
	return titleLine(title, status, width) + "\n" + truncate(m.tabLine(), width) + "\n" + m.activeView().View() + "\n" + truncate(m.footer(), width)
}

// titleStatusMinGap is the number of columns between the title and the status when the terminal
// is too narrow to right-align the status.
// It is 2, because with 1 the login at the end of the title and the status read as one run.
const titleStatusMinGap = 2

// titleLine returns a line with the title on the left and the status aligned to the right edge.
// If the width is not enough, it keeps the title and truncates the status.
func titleLine(title, status string, width int) string {
	if status == "" {
		return truncate(title, width)
	}
	gap := max(width-ansi.StringWidth(title)-ansi.StringWidth(status), titleStatusMinGap)
	return truncate(title+strings.Repeat(" ", gap)+status, width)
}

// activeTabStyle is how the name of the tab being shown is drawn. It is not marked with
// characters, such as by enclosing it in [ ], because that was not recognizable as a row of tabs.
var activeTabStyle = lipgloss.NewStyle().Reverse(true)

// tabLine lays out the tab names, showing the active tab in reverse video and the other one
// faint.
// The list tab name gets the count once the list has been fetched, so the number of PRs the viewer
// has to handle is visible before switching.
func (m Model) tabLine() string {
	openPullRequestsName := "open PRs"
	if prs := m.openPullRequests.prs; prs != nil {
		openPullRequestsName = fmt.Sprintf("open PRs (%d)", prs.TotalCount)
	}
	renderTab := func(name string, isActive bool) string {
		if isActive {
			return activeTabStyle.Render(" " + name + " ")
		}
		return faintStyle.Render(" " + name + " ")
	}
	line := renderTab("timeline", m.activeTab == tabTimeline) +
		faintStyle.Render("│") +
		renderTab(openPullRequestsName, m.activeTab == tabOpenPullRequests)
	if m.isCompressed {
		line += faintStyle.Render("  compressed")
	}
	return line
}

func (m Model) statusLine() string {
	if m.isFetching || m.nextPollAt.IsZero() {
		return m.shortStatusLine()
	}
	return m.shortStatusLine() + faintStyle.Render(" · every "+m.interval.String())
}

// shortStatusLine is statusLine without the interval. It is used when the title is long and the
// line does not fit.
// The interval is dropped first because it does not change after startup and is less needed than
// the time of the next fetch.
func (m Model) shortStatusLine() string {
	if m.isFetching {
		// spinner.Dot frames include a trailing space
		return m.spinner.View() + faintStyle.Render("checking...")
	}
	if m.nextPollAt.IsZero() {
		return ""
	}
	text := "next " + m.nextPollAt.Format(clockLayout)
	// checked shows only the time of a successful round, because the time of a failed round would
	// read as if the fetch had succeeded.
	if !m.lastCheckedAt.IsZero() {
		text = fmt.Sprintf("checked %s · %s", m.lastCheckedAt.Format(clockLayout), text)
	}
	return faintStyle.Render(text)
}

// footerSeparator is the space between footer items. It is two spaces, because with three the
// timeline tab, with tab: switch added, is 85 columns wide and the trailing q: quit gets cut off
// on an 80-column terminal.
const footerSeparator = "  "

func (m Model) footer() string {
	// The timeline tab's hints fill exactly 80 columns. ↑/↓: scroll was dropped to make room for
	// the compress hint, because the arrow keys are the one thing people try without being told.
	// Both compress hints are 11 columns wide, so toggling does not change the footer width.
	compressHint := "c: compress"
	if m.isCompressed {
		compressHint = "c: show all"
	}
	keyHints := []string{"g/G: top/bottom"}
	if m.activeTab == tabTimeline {
		keyHints = append(keyHints, "space: mark read")
	}
	keyHints = append(keyHints, compressHint, "tab: switch", "r: refresh", "q: quit")
	keys := faintStyle.Render(strings.Join(keyHints, footerSeparator))
	// Errors and warnings go before the key hints. If they came after, the key hints alone would
	// use up nearly all of an 80-column terminal, and truncation would cut off the message.
	switch {
	case m.lastErr != nil:
		// A failed round does not advance tracker's search range, so its updates are refetched
		// together on the next success.
		return closedStyle.Render("error: "+oneLine(m.lastErr.Error())) + footerSeparator + keys
	case m.missingResultsWarning != "":
		return draftStyle.Render(oneLine(m.missingResultsWarning)) + footerSeparator + keys
	case m.truncatedWarning != "":
		return draftStyle.Render(m.truncatedWarning) + footerSeparator + keys
	}
	return keys
}

// oneLine fits a message that may span multiple lines (such as an HTTP error from the GitHub API)
// on a single footer line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
