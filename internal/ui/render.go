package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
)

// Colors are chosen to be distinguishable on a terminal with a black background.
// Lines pack their elements without aligning columns, so each element gets its own color to make
// the boundaries between elements visible.
var (
	// 117 is a brighter shade of the same blue as the repository name's 75; together with bold, it
	// makes separator lines stand out more than header lines.
	separatorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("117"))
	faintStyle     = lipgloss.NewStyle().Faint(true)
	repoStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("75"))  // blue
	actionStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("214")) // orange; approved, merged, etc. get their own colors in eventKinds
	// Cyan. Pinks (213 and the like) are rounded on 16-color terminals to the same magenta as the
	// merged purple, and become indistinguishable from it.
	userStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("81"))
	// Titles use 252, one step darker than pure white (231), so colored numbers and user names do
	// not get buried.
	textStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))

	// PR / issue states follow GitHub's display: open is green, draft is gray, merged is purple, and
	// closed is red.
	// Purple 141 and red 203 are bright codes, because dark ones like 54 or 124 sink into a black
	// background.
	// Draft's 245 is brighter than the 240 of read graph lines, so it stays readable as body text.
	openStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	draftStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	mergedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("141"))
	closedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))

	// The same green as open PR numbers and approved, because a dark green like 28 sinks into a
	// black background and gets overlooked.
	// The marker, dot, and line appear only in the leftmost gutter, so they can be told apart by
	// position even in the same color.
	unreadStyle = openStyle
	// Read dots and lines should recede behind the body text, so they use a gray darker than
	// draft's 245.
	readGraphStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

// The leftmost gutter is 4 columns: new marker, space, dot or line, space.
// The new marker is ▐, which fills the right half, because ▎ is too thin and easy to miss, █ is
// too heavy, and ▌ sticks to the left edge of the terminal and looks cramped.
// Unread and read are distinguished by a difference in shape, the presence of the marker, so they
// can be told apart even on terminals that cannot show color.
const (
	unreadMarker = "▐"
	itemMarker   = "●"
	eventMarker  = "│"
)

// lineKind is the kind of a rendered line. What goes in the leftmost gutter depends on the kind.
type lineKind int

const (
	lineSeparator lineKind = iota
	lineItemHeader
	lineURL
	lineEvent
	lineKindCount
)

// batchLine is a single line without the gutter and before truncation.
type batchLine struct {
	kind  lineKind
	text  string
	width int // display width of text
}

// RenderOptions controls how a Batch is rendered.
type RenderOptions struct {
	// Viewer is the viewer's own login. It is used to render the viewer's own actions faint.
	Viewer string
	// Width is the display width lines are truncated to. Zero or less means no truncation.
	Width int
	// ShowURL reports whether to add a line with the PR / issue URL after each header line.
	ShowURL bool
	// IsTUI reports whether, for the TUI, to add a gutter with the new marker, dot, and line at the
	// left of each line, make header lines and URL lines OSC 8 links, and put botIcon before bot
	// names.
	// -dump does not use it, so that no invisible escape sequences end up in output read through a
	// pipe.
	IsTUI bool
}

// RenderBatches renders all Batches with the newest on top. Each Batch is rendered as a
// "--- HH:MM ---" separator line followed, for each PR / issue, by an "owner/repo PR#123 title"
// header line and indented "time action user" event lines.
// PRs / issues are ordered by their latest event, newest first, and events are also newest first.
// A separator line shows the date only when it differs from that of the previous (older) Batch.
// batches is passed oldest first; when IsTUI is set, the gutter shows the first readCount batches
// as read and newer ones as unread.
func RenderBatches(batches []timeline.Batch, readCount int, opts RenderOptions) string {
	var cache batchRenderCache
	return cache.render(batches, readCount, opts, nil)
}

// finishedItemKeys returns the Keys of the PRs / issues whose latest known state is merged or
// closed. The latest known state is the one in the newest Batch the item appears in.
func finishedItemKeys(batches []timeline.Batch) map[string]bool {
	keys := map[string]bool{}
	for _, b := range batches {
		for _, e := range b.Entries {
			keys[e.Item.Key()] = isFinished(e.Item)
		}
	}
	return keys
}

func isFinished(item github.Item) bool {
	return item.State == "MERGED" || item.State == "CLOSED"
}

// batchRenderCache keeps, for each Batch, the lines of its entries without the gutter and before
// truncation, so that already rendered Batches are not rendered again.
// The gutter, truncation, and hiding entries are applied when joining, so marking Batches as read,
// resizing the terminal, or toggling compress mode does not cause re-rendering either.
// It assumes Batches are only appended and never change, and keeps batches[i] in blocks[i].
//
// Capping the number of kept Batches would be simpler, but it is not done because it would lose
// the history that can be scrolled back through.
type batchRenderCache struct {
	// bodyOpts is the RenderOptions blocks were rendered with. Width, which does not change line
	// contents, is kept at 0.
	bodyOpts RenderOptions
	blocks   []renderedBatch
}

// renderedBatch is a Batch rendered without its separator line. The separator is rendered when
// joining, because whether it shows the date depends on which older Batch is shown right below it.
type renderedBatch struct {
	checkedAt time.Time
	entries   []renderedEntry
}

type renderedEntry struct {
	key   string // Key of the PR / issue
	lines []batchLine
}

// render returns the same result as RenderBatches, leaving out the entries of PRs / issues in
// hiddenKeys and the Batches whose entries are all hidden. It returns an empty string if nothing
// is left.
func (c *batchRenderCache) render(batches []timeline.Batch, readCount int, opts RenderOptions, hiddenKeys map[string]bool) string {
	bodyOpts := opts
	bodyOpts.Width = 0
	if bodyOpts != c.bodyOpts || len(c.blocks) > len(batches) {
		c.bodyOpts = bodyOpts
		c.blocks = nil
	}
	for _, b := range batches[len(c.blocks):] {
		c.blocks = append(c.blocks, renderBatchBody(b, bodyOpts))
	}

	var shown []int // indexes of the Batches to show, oldest first
	for i, block := range c.blocks {
		isAllHidden := len(block.entries) > 0 && !slices.ContainsFunc(block.entries, func(e renderedEntry) bool { return !hiddenKeys[e.key] })
		if !isAllHidden {
			shown = append(shown, i)
		}
	}

	var gutters gutterSet
	if opts.IsTUI {
		gutters = newGutterSet()
	}
	var sb strings.Builder
	writeLine := func(l batchLine, isUnread bool) {
		g := gutters.cell(l.kind, isUnread)
		sb.WriteString(g.text)
		sb.WriteString(fitLine(l, opts.Width, g.width))
	}
	for k, i := range slices.Backward(shown) {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		block := c.blocks[i]
		var prevCheckedAt time.Time
		if k > 0 {
			prevCheckedAt = c.blocks[shown[k-1]].checkedAt
		}
		isUnread := i >= readCount
		writeLine(newBatchLine(lineSeparator, separator(block.checkedAt, prevCheckedAt)), isUnread)
		for _, e := range block.entries {
			if hiddenKeys[e.key] {
				continue
			}
			for _, l := range e.lines {
				sb.WriteByte('\n')
				writeLine(l, isUnread)
			}
		}
	}
	return sb.String()
}

// fitLine truncates l to the terminal width width minus the gutter width gutterWidth.
// Lines that fit are returned without being re-parsed by ansi.Truncate, so that each re-render
// does not scan the whole history.
func fitLine(l batchLine, width, gutterWidth int) string {
	if width <= 0 {
		return l.text
	}
	// Keep 1 column of body even on terminals narrower than the gutter, because truncate treats 0
	// as "do not truncate".
	bodyWidth := max(width-gutterWidth, 1)
	if l.width <= bodyWidth {
		return l.text
	}
	return truncate(l.text, bodyWidth)
}

// gutterCell is a rendered leftmost gutter and its display width.
type gutterCell struct {
	text  string
	width int
}

// gutterSet holds the leftmost gutter pre-rendered for each combination of read state and line
// kind.
// The gutter has only as many shapes as there are combinations, so there is no need to render it
// and measure its width for each line.
// The zero value is used when no gutter is added, and returns an empty gutter for every line.
type gutterSet struct {
	read, unread [lineKindCount]gutterCell
}

// newGutterSet renders the gutters. It is not built once as a package variable so that it follows
// later switches of the lipgloss color profile (in tests, for example). It renders only 8
// variants, regardless of the number of lines.
func newGutterSet() gutterSet {
	var s gutterSet
	for kind := range lineKindCount {
		s.read[kind] = newGutterCell(gutter(kind, false))
		s.unread[kind] = newGutterCell(gutter(kind, true))
	}
	return s
}

func newGutterCell(text string) gutterCell {
	return gutterCell{text: text, width: ansi.StringWidth(text)}
}

func (s *gutterSet) cell(kind lineKind, isUnread bool) gutterCell {
	if isUnread {
		return s.unread[kind]
	}
	return s.read[kind]
}

// gutter returns the leftmost gutter. Separator lines start at the column of the dots and lines,
// so that the start of a group appears one step further out than the PR / issue headers.
func gutter(kind lineKind, isUnread bool) string {
	newMark, graphStyle := " ", readGraphStyle
	if isUnread {
		newMark, graphStyle = unreadStyle.Render(unreadMarker), unreadStyle
	}
	switch kind {
	case lineItemHeader:
		return newMark + " " + graphStyle.Render(itemMarker) + " "
	case lineURL, lineEvent:
		return newMark + " " + graphStyle.Render(eventMarker) + " "
	}
	return newMark + " "
}

func renderBatchBody(b timeline.Batch, opts RenderOptions) renderedBatch {
	rb := renderedBatch{checkedAt: b.CheckedAt}
	for _, e := range b.Entries {
		rb.entries = append(rb.entries, renderedEntry{key: e.Item.Key(), lines: entryLines(e, b.CheckedAt, opts)})
	}
	return rb
}

func entryLines(e timeline.Entry, checkedAt time.Time, opts RenderOptions) []batchLine {
	events := entryEvents(e)
	var linkURL string
	if opts.IsTUI {
		linkURL = e.Item.URL
	}
	tone := headerNormal
	isOnlyViewer := !slices.ContainsFunc(events, func(ev displayEvent) bool { return ev.Actor != opts.Viewer })
	if isOnlyViewer {
		tone = headerFaint
	}
	lines := []batchLine{newBatchLine(lineItemHeader, renderItemHeader(e.Item, tone, linkURL))}
	if url := e.Item.URL; opts.ShowURL && url != "" {
		lines = append(lines, newBatchLine(lineURL, eventIndent+renderURL(url, linkURL)))
	}
	for _, ev := range events {
		lines = append(lines, newBatchLine(lineEvent, renderEventLine(ev, e.Item.Repo, checkedAt, opts)))
	}
	return lines
}

func newBatchLine(kind lineKind, text string) batchLine {
	return batchLine{kind: kind, text: text, width: ansi.StringWidth(text)}
}

// renderURL renders the body of a URL line faint. If linkURL is not empty, it makes the body a
// link to linkURL and underlines it.
func renderURL(url, linkURL string) string {
	return hyperlink(faintStyle.Underline(linkURL != "").Render(url), linkURL)
}

// hyperlink wraps text in an OSC 8 link to url. If url is empty, it returns text as is.
// Even if truncation cuts the body, ansi.Truncate keeps escape sequences, so the link stays
// closed.
func hyperlink(text, url string) string {
	if url == "" {
		return text
	}
	return ansi.SetHyperlink(url) + text + ansi.ResetHyperlink()
}

// truncate truncates line to a display width, because the viewport lets long lines overflow
// instead of wrapping them.
// A width of 0 or less (when there is no terminal width, such as with -dump) means no truncation.
func truncate(line string, width int) string {
	if width <= 0 {
		return line
	}
	return ansi.Truncate(line, width, "…")
}

func separator(checkedAt, prevCheckedAt time.Time) string {
	label := checkedAt.Format(clockLayout)
	if !prevCheckedAt.IsZero() {
		label = formatTimeOnDayOf(checkedAt, prevCheckedAt)
	}
	return separatorStyle.Render("--- " + label + " ---")
}

// entryEvents returns the events of e to display, collapsed and newest first.
func entryEvents(e timeline.Entry) []displayEvent {
	events := collapseEvents(e.Events)
	// Reversing alone, without sorting, gives newest-first order because e.Events is oldest first
	// and collapseEvents uses the time of the last event for a collapsed line. Events in the same
	// minute (such as a review request and an assignment at PR creation) also end up newest first.
	slices.Reverse(events)
	return events
}

// eventIndent is the indent of event lines, to tell them apart from header lines.
const eventIndent = "  "

// headerTone is the tone of a header line.
type headerTone int

const (
	headerNormal headerTone = iota
	headerFaint             // faint overall, without colors; used for PRs / issues with only the viewer's own actions
	headerDraft             // repository name and title in the same gray as the number; used for drafts in the open PR list
)

// renderItemHeader renders an "owner/repo PR#123 Fix typo" header line.
// The PR#123 / IS#45 part is colored by the PR / issue state (open / draft / merged / closed).
// If linkURL is not empty, the "owner/repo PR#123" part becomes a link to linkURL and is
// underlined.
// The title is not included, because including it would put long underlines on every header and
// make the screen noisy.
// tone changes the tone of the whole header.
func renderItemHeader(item github.Item, tone headerTone, linkURL string) string {
	repoSt, numberSt, gapSt, titleSt := repoStyle, itemStateStyle(item).Bold(true), lipgloss.NewStyle(), textStyle
	switch tone {
	case headerFaint:
		repoSt, numberSt, gapSt, titleSt = faintStyle, faintStyle, faintStyle, faintStyle
	case headerDraft:
		// Keep the number bold so it is easy to find within the line
		repoSt, titleSt = draftStyle, draftStyle
	}
	isLinked := linkURL != ""
	ref := repoSt.Underline(isLinked).Render(item.Repo) +
		gapSt.Underline(isLinked).Render(" ") +
		numberSt.Underline(isLinked).Render(numberLabel(item.Kind, item.Number))
	return hyperlink(ref, linkURL) + gapSt.Render(" ") + titleSt.Render(item.Title)
}

// numberLabel returns "PR#123" / "IS#45".
func numberLabel(kind github.Kind, number int) string {
	prefix := "IS"
	if kind == github.KindPullRequest {
		prefix = "PR"
	}
	return fmt.Sprintf("%s#%d", prefix, number)
}

// refLabel writes ref as "PR#123" if it is in the same repository as itemRepo, and as
// "owner/repo PR#123" otherwise.
func refLabel(ref github.Ref, itemRepo string) string {
	label := numberLabel(ref.Kind, ref.Number)
	if ref.Repo == itemRepo {
		return label
	}
	return ref.Repo + " " + label
}

// botIcon is the marker put before bot names in the TUI.
// It is not added in -dump, because it would change the output format and break programs that
// parse the lines.
const botIcon = "🤖"

// renderEventLine renders an event line such as "  14:01 review requested dave → you, erin" or
// "  14:01 referenced in PR#12 dave".
// itemRepo is the repository of the PR / issue the event happened on; the repository name of the
// source is omitted when it is the same repository.
func renderEventLine(ev displayEvent, itemRepo string, checkedAt time.Time, opts RenderOptions) string {
	// The viewer's own actions are rendered faint as a whole line, without per-element colors, so
	// that they stand out less than other people's activity.
	// They are not hidden, because the viewer's push can lead to CI reruns or re-requested reviews,
	// and they are worth keeping as chronological context.
	isViewer := ev.Actor == opts.Viewer
	render := func(st lipgloss.Style, s string) string {
		if isViewer {
			return s
		}
		return st.Render(s)
	}

	kind := eventKindOf(ev.Type)
	parts := []string{
		render(faintStyle, formatTimeOnDayOf(ev.At, checkedAt)),
		render(kind.style, kind.label(ev.Count)),
	}
	if ev.Source != nil {
		parts = append(parts, render(kind.style, "in")+" "+render(repoStyle, refLabel(*ev.Source, itemRepo)))
	}
	actor := render(userStyle, ev.Actor)
	if opts.IsTUI && ev.IsActorBot {
		actor = botIcon + actor
	}
	parts = append(parts, actor)
	if len(ev.Targets) > 0 {
		parts = append(parts, render(faintStyle, "→")+" "+render(userStyle, strings.Join(ev.Targets, ", ")))
	}
	line := eventIndent + strings.Join(parts, " ")
	if isViewer {
		return faintStyle.Render(line)
	}
	return line
}

func itemStateStyle(item github.Item) lipgloss.Style {
	switch item.State {
	case "MERGED":
		return mergedStyle
	case "CLOSED":
		if item.Kind == github.KindIssue && item.StateReason == "COMPLETED" {
			// Following GitHub's display, issues closed as completed use the same purple as merged
			// PRs.
			return mergedStyle
		}
		return closedStyle
	}
	if item.IsDraft {
		return draftStyle
	}
	return openStyle
}

// displayEvent is an event collapsed for display.
type displayEvent struct {
	github.Event
	Count   int      // number of consecutive comments, commits, or reviews by the same person collapsed into this one
	Targets []string // targets of consecutive review requests or assignments by the same person collapsed into this one; empty targets are excluded
}

// collapseEvents collapses consecutive events of the same kind by the same person into one line,
// so that a single PR does not take over the screen with a run of review requests right after it
// is created or with consecutive bot comments. A collapsed line takes the time of the last event.
func collapseEvents(events []github.Event) []displayEvent {
	var out []displayEvent
	for _, ev := range events {
		if n := len(out); n > 0 && mergeInto(&out[n-1], ev) {
			continue
		}
		out = append(out, newDisplayEvent(ev))
	}
	return out
}

// mergeInto merges ev into last if ev is an event of the same kind by the same person as last
// and of a kind that can be collapsed, and reports whether it merged.
func mergeInto(last *displayEvent, ev github.Event) bool {
	if ev.Actor != last.Actor || ev.Type != last.Type {
		return false
	}
	switch eventKindOf(ev.Type).collapse {
	case collapseByCount:
		last.Count++
	case collapseByTargets:
		last.Targets = appendTarget(last.Targets, ev.Target)
	default:
		return false
	}
	last.At = ev.At
	return true
}

// unknownActor is the actor shown on lines for events whose actor is unknown (EventUpdated),
// because an empty actor would make the line look like it is missing the actor field.
const unknownActor = "-"

func newDisplayEvent(ev github.Event) displayEvent {
	if ev.Actor == "" {
		ev.Actor = unknownActor
	}
	return displayEvent{Event: ev, Count: 1, Targets: appendTarget(nil, ev.Target)}
}

// appendTarget appends target to targets. It skips targets that could not be fetched (empty
// strings), for example because the account was deleted, and duplicates caused by a request being
// withdrawn and made again.
func appendTarget(targets []string, target string) []string {
	if target == "" || slices.Contains(targets, target) {
		return targets
	}
	return append(targets, target)
}

// collapseMode is how consecutive events of the same kind by the same person are collapsed into
// one line.
type collapseMode int

const (
	collapseNone      collapseMode = iota
	collapseByCount                // count the events
	collapseByTargets              // list the targets
)

// eventKind is how each kind of event is displayed.
type eventKind struct {
	label    func(count int) string // action part of the line; count is the number of collapsed events
	style    lipgloss.Style
	collapse collapseMode
}

var eventKinds = map[github.EventType]eventKind{
	github.EventCommented:        {label: countedLabel("commented"), style: actionStyle, collapse: collapseByCount},
	github.EventApproved:         {label: fixedLabel("approved"), style: openStyle},
	github.EventChangesRequested: {label: fixedLabel("changes requested"), style: closedStyle},
	github.EventReviewed:         {label: countedLabel("reviewed"), style: actionStyle, collapse: collapseByCount},
	github.EventReplied:          {label: countedLabel("replied"), style: actionStyle, collapse: collapseByCount},
	github.EventCommitted:        {label: pushedLabel, style: actionStyle, collapse: collapseByCount},
	github.EventMerged:           {label: fixedLabel("merged"), style: mergedStyle},
	github.EventClosed:           {label: fixedLabel("closed"), style: closedStyle},
	github.EventReopened:         {label: fixedLabel("reopened"), style: actionStyle},
	github.EventReviewRequested:  {label: fixedLabel("review requested"), style: actionStyle, collapse: collapseByTargets},
	github.EventReadyForReview:   {label: fixedLabel("ready for review"), style: actionStyle},
	github.EventConvertedToDraft: {label: fixedLabel("converted to draft"), style: actionStyle},
	github.EventForcePushed:      {label: fixedLabel("force-pushed"), style: actionStyle},
	github.EventAssigned:         {label: fixedLabel("assigned"), style: actionStyle, collapse: collapseByTargets},
	github.EventReferenced:       {label: fixedLabel("referenced"), style: actionStyle},
	github.EventUpdated:          {label: fixedLabel("updated"), style: actionStyle},
}

// eventKindOf returns how kind t is displayed. Kinds missing from the table are shown as updated.
// Entries missing from the table are caught by TestEventKinds_CoverAllEventTypes; it does not
// panic, so that the TUI does not crash at run time.
func eventKindOf(t github.EventType) eventKind {
	if k, ok := eventKinds[t]; ok {
		return k
	}
	return eventKinds[github.EventUpdated]
}

func fixedLabel(label string) func(int) string {
	return func(int) string { return label }
}

func countedLabel(verb string) func(int) string {
	return func(count int) string {
		if count == 1 {
			return verb
		}
		return fmt.Sprintf("%s (%d)", verb, count)
	}
}

func pushedLabel(count int) string {
	if count == 1 {
		return "pushed 1 commit"
	}
	return fmt.Sprintf("pushed %d commits", count)
}

const (
	clockLayout     = "15:04"
	dateClockLayout = "01/02 15:04"
	dateLayout      = "01/02"
	yearDateLayout  = "2006/01/02"
)

// formatTimeOnDayOf writes t in ref's time zone: only the time if it is on the same day as ref,
// and the date as well if it is on a different day (events reached back to with -since, separator
// lines that cross midnight, and so on).
func formatTimeOnDayOf(t, ref time.Time) string {
	t = t.In(ref.Location())
	ty, tm, td := t.Date()
	ry, rm, rd := ref.Date()
	if ty == ry && tm == rm && td == rd {
		return t.Format(clockLayout)
	}
	return t.Format(dateClockLayout)
}

// NoUpdatesText is the message shown when there have been no updates since since, the start of
// the search range.
func NoUpdatesText(since time.Time) string {
	return fmt.Sprintf("No updates since %s.", since.Format(dateClockLayout))
}

// involvementLabels are the display names of the reasons an open PR is in the list.
var involvementLabels = map[github.Involvement]string{
	github.InvolvementAuthor:              "yours",
	github.InvolvementReviewRequested:     "requested",
	github.InvolvementAssigned:            "assigned",
	github.InvolvementReviewed:            "reviewed",
	github.InvolvementTeamReviewRequested: "team",
	github.InvolvementUnknown:             "involved",
}

// involvementLabelWidth is the width of the reason column, fitted to the longest display name.
var involvementLabelWidth = func() int {
	width := 0
	for _, label := range involvementLabels {
		width = max(width, ansi.StringWidth(label))
	}
	return width
}()

// updatedAtWidth is the width of the time column in the list, fitted to the longest format,
// dateClockLayout.
const updatedAtWidth = len(dateClockLayout)

// openPullRequestColumnGap is the space between columns in the list. It is two spaces, because
// with one, the right-aligned time and the left-aligned reason read as one run.
const openPullRequestColumnGap = "  "

// openPullRequestList is what is drawn in the list tab.
type openPullRequestList struct {
	prs       github.OpenPullRequests
	checkedAt time.Time // start time of the round that fetched prs
	// now is the reference that decides how the times on lines are written. If a fetch after prs
	// failed, it is the start time of that round.
	// checkedAt is not used as the reference because, if refetching keeps failing past midnight,
	// yesterday's updates could be read as times of today.
	now       time.Time
	updateErr error // error from a failed fetch after prs
	// isAwaitingOnly reports whether to show only the PRs isAwaitingReview reports.
	isAwaitingOnly bool
}

// renderOpenPullRequests renders the list of open PRs as a count line followed by lines like
// "  14:03  yours      owner/repo PR#123 title".
// The time is updatedAt written with formatUpdatedAt and right-aligned, followed by the reason the
// PR is in the list.
// After the count line, it shows that refetching failed and that some PRs could not be read.
// If some PRs did not fit in the list, it shows "  and N more" at the end.
func renderOpenPullRequests(list openPullRequestList, opts RenderOptions) string {
	prs := list.prs
	shownItems := prs.Items
	if list.isAwaitingOnly {
		shownItems = slices.DeleteFunc(slices.Clone(prs.Items), func(pr github.OpenPullRequest) bool { return !isAwaitingReview(pr) })
	}
	asOf := " · as of " + formatTimeOnDayOf(list.checkedAt, list.now)
	lines := []string{faintStyle.Render(openPullRequestsHeading(prs.TotalCount, len(shownItems), list.isAwaitingOnly) + asOf)}
	if list.updateErr != nil {
		lines = append(lines, draftStyle.Render("could not update: "+oneLine(list.updateErr.Error())))
	}
	if prs.NumUnreadable > 0 {
		lines = append(lines, draftStyle.Render(fmt.Sprintf("%d could not be read: %s", prs.NumUnreadable, strings.Join(prs.PartialErrors, "; "))))
	}
	headerIndent := strings.Repeat(" ", len(eventIndent)+updatedAtWidth+len(openPullRequestColumnGap)+involvementLabelWidth+len(openPullRequestColumnGap))
	for _, pr := range shownItems {
		var linkURL string
		if opts.IsTUI {
			linkURL = pr.URL
		}
		updatedAt := fmt.Sprintf("%*s", updatedAtWidth, formatUpdatedAt(pr.UpdatedAt, list.now))
		// Do not fade the viewer's own PRs either: the list is for seeing the PRs the viewer has to
		// handle, and the viewer's own PRs are exactly the ones that should catch the eye
		tone := headerNormal
		if pr.IsDraft {
			tone = headerDraft
		}
		lines = append(lines, eventIndent+faintStyle.Render(updatedAt)+openPullRequestColumnGap+
			renderInvolvement(pr)+openPullRequestColumnGap+renderItemHeader(pr.Item, tone, linkURL))
		if opts.ShowURL && pr.URL != "" {
			lines = append(lines, headerIndent+renderURL(pr.URL, linkURL))
		}
	}
	if more := prs.TotalCount - len(prs.Items) - prs.NumUnreadable; more > 0 {
		lines = append(lines, eventIndent+faintStyle.Render(fmt.Sprintf("and %d more", more)))
	}
	for i, l := range lines {
		lines[i] = truncate(l, opts.Width)
	}
	return strings.Join(lines, "\n")
}

// openPullRequestsHeading returns the heading of the list, such as "15 open pull requests", or
// "2 of 15 open pull requests awaiting review" when only PRs awaiting review are shown.
func openPullRequestsHeading(totalCount, shownCount int, isAwaitingOnly bool) string {
	if totalCount == 0 {
		return "No open pull requests"
	}
	noun := "open pull requests"
	if totalCount == 1 {
		noun = "open pull request"
	}
	if isAwaitingOnly {
		return fmt.Sprintf("%d of %d %s awaiting review", shownCount, totalCount, noun)
	}
	return fmt.Sprintf("%d %s", totalCount, noun)
}

// renderInvolvement renders the reason a PR is in the list, left-aligned to the column width.
// Reasons of PRs awaiting the viewer's review are highlighted in the same color as timeline
// actions, and the rest are faint.
func renderInvolvement(pr github.OpenPullRequest) string {
	label := fmt.Sprintf("%-*s", involvementLabelWidth, involvementLabels[pr.Involvement])
	if isAwaitingReview(pr) {
		return actionStyle.Render(label)
	}
	return faintStyle.Render(label)
}

// isAwaitingReview reports whether pr may be waiting for the viewer's review.
// Team review requests count when nobody has reviewed yet, because, as with personal requests, it
// may be the viewer's turn to look.
func isAwaitingReview(pr github.OpenPullRequest) bool {
	isAwaitingTeamReview := pr.Involvement == github.InvolvementTeamReviewRequested && !pr.HasHumanReview
	return pr.Involvement == github.InvolvementReviewRequested || isAwaitingTeamReview
}

// formatUpdatedAt writes a time in the list more coarsely the further it is from now: the time if
// today, the date and time if this month, the date if this year, and the year, month, and day
// before that. The year is shown because otherwise updates from earlier years could not be told
// apart from those on the same date this year.
//
// Updates after now are written as the time only. now is the start time of the fetch, and a PR
// updated before the response arrives across a day or month boundary would otherwise be shown
// with a coarse date even though it was just updated.
func formatUpdatedAt(t, now time.Time) string {
	t = t.In(now.Location())
	switch {
	case t.After(now):
		return t.Format(clockLayout)
	case t.Year() == now.Year() && t.Month() == now.Month():
		return formatTimeOnDayOf(t, now)
	case t.Year() == now.Year():
		return t.Format(dateLayout)
	}
	return t.Format(yearDateLayout)
}
