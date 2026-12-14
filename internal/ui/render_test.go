package ui

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
	"github.com/ToshihitoKon/gh-timeline/internal/timeline"
)

var jst = time.FixedZone("JST", 9*60*60)

// timeAt returns hh:mm on the tests' reference date (2026-11-20 JST).
func timeAt(hh, mm int) time.Time {
	return time.Date(2026, 11, 20, hh, mm, 0, 0, jst)
}

func entry(events ...github.Event) timeline.Entry {
	return timeline.Entry{
		Item: github.Item{
			Kind: github.KindPullRequest, Repo: "o/r", Number: 7, Title: "Add feature",
			State: "OPEN", UpdatedAt: timeAt(14, 0),
		},
		Events: events,
	}
}

func ev(t github.EventType, actor string, hh, mm int) github.Event {
	return github.Event{Type: t, Actor: actor, At: timeAt(hh, mm)}
}

// renderBatch renders a single Batch as unread. If opts.IsTUI is false, it omits the left gutter,
// as -dump does.
func renderBatch(b timeline.Batch, opts RenderOptions) string {
	return RenderBatches([]timeline.Batch{b}, 0, opts)
}

func TestEventKinds_CoverAllEventTypes(t *testing.T) {
	for typ := range github.EventTypeCount {
		if k, ok := eventKinds[typ]; !ok || k.label == nil {
			t.Errorf("eventKinds has no entry for EventType %d", typ)
		}
	}
}

func TestEventKindOf_LabelsByKindAndCount(t *testing.T) {
	tests := []struct {
		typ   github.EventType
		count int
		want  string
	}{
		{github.EventCommented, 1, "commented"},
		{github.EventCommented, 3, "commented (3)"},
		{github.EventApproved, 1, "approved"},
		{github.EventChangesRequested, 1, "changes requested"},
		{github.EventReviewed, 2, "reviewed (2)"},
		{github.EventReplied, 2, "replied (2)"},
		{github.EventCommitted, 1, "pushed 1 commit"},
		{github.EventCommitted, 2, "pushed 2 commits"},
		{github.EventMerged, 1, "merged"},
		{github.EventClosed, 1, "closed"},
		{github.EventReopened, 1, "reopened"},
		{github.EventReviewRequested, 1, "review requested"},
		{github.EventReadyForReview, 1, "ready for review"},
		{github.EventConvertedToDraft, 1, "converted to draft"},
		{github.EventForcePushed, 1, "force-pushed"},
		{github.EventAssigned, 1, "assigned"},
		{github.EventReferenced, 1, "referenced"},
		{github.EventUpdated, 1, "updated"},
		{github.EventType(-1), 1, "updated"}, // a type not in the table
	}
	for _, tt := range tests {
		if got := eventKindOf(tt.typ).label(tt.count); got != tt.want {
			t.Errorf("label of EventType %d with count %d = %q, want %q", tt.typ, tt.count, got, tt.want)
		}
	}
}

func TestRenderBatches_CollapsesOnlyCountedAndTargetedKinds(t *testing.T) {
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries: []timeline.Entry{entry(
			ev(github.EventReviewed, "alice", 13, 0),
			ev(github.EventReviewed, "alice", 13, 1),
			ev(github.EventForcePushed, "bob", 13, 10),
			ev(github.EventForcePushed, "bob", 13, 11),
		)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:11 force-pushed bob",
		"  13:10 force-pushed bob",
		"  13:01 reviewed (2) alice",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_CollapsedTargetsShownOnce(t *testing.T) {
	// Requesting, cancelling, and re-requesting a review within one poll fetches consecutive
	// events for the same requested reviewer
	request := ev(github.EventReviewRequested, "alice", 13, 0)
	request.Target = "bob"
	again := ev(github.EventReviewRequested, "alice", 13, 2)
	again.Target = "bob"
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entry(request, again)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:02 review requested alice → bob",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_ShowsReferenceSourceWithRepoOnlyFromOtherRepo(t *testing.T) {
	samePR := ev(github.EventReferenced, "alice", 13, 0)
	samePR.Source = &github.Ref{Kind: github.KindPullRequest, Repo: "o/r", Number: 9}
	otherIssue := ev(github.EventReferenced, "alice", 13, 1)
	otherIssue.Source = &github.Ref{Kind: github.KindIssue, Repo: "x/y", Number: 3}
	unknown := ev(github.EventReferenced, "bob", 13, 2) // the reference source could not be read
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entry(samePR, otherIssue, unknown)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:02 referenced bob",
		"  13:01 referenced in x/y IS#3 alice",
		"  13:00 referenced in PR#9 alice",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_ShowsTargetOfAnyKind(t *testing.T) {
	commented := ev(github.EventCommented, "alice", 13, 0)
	commented.Target = "bob"
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entry(commented)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:00 commented alice → bob",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_GroupsEventsByItemNewestFirst(t *testing.T) {
	other := entry(ev(github.EventCommented, "bob", 13, 55))
	other.Item.Kind = github.KindIssue
	other.Item.Number = 8
	other.Item.Title = "Bug"
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries: []timeline.Entry{
			entry(
				ev(github.EventCommitted, "me", 13, 50),
				ev(github.EventCommitted, "me", 13, 51),
				ev(github.EventApproved, "alice", 14, 0),
			),
			other,
		},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature", // the PR / issue with the newer latest event comes first
		"  14:00 approved alice",
		"  13:51 pushed 2 commits me",
		"o/r IS#8 Bug",
		"  13:55 commented bob",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_CollapsesNoisyEvents(t *testing.T) {
	withTarget := func(e github.Event, target string) github.Event {
		e.Target = target
		return e
	}
	request := ev(github.EventReviewRequested, "alice", 13, 0)
	assign := ev(github.EventAssigned, "alice", 13, 1)
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries: []timeline.Entry{entry(
			withTarget(request, "bob"),
			withTarget(request, "carol"),
			withTarget(assign, "bob"),
			withTarget(assign, "carol"),
			ev(github.EventCommented, "bot", 13, 10),
			ev(github.EventCommented, "bot", 13, 11),
			ev(github.EventReplied, "dave", 13, 20),
			ev(github.EventReplied, "dave", 13, 21),
		)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:21 replied (2) dave",
		"  13:11 commented (2) bot",
		"  13:01 assigned alice → bob, carol",
		"  13:00 review requested alice → bob, carol",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_DateShownWhenDayChanges(t *testing.T) {
	prev := time.Date(2026, 11, 19, 23, 58, 0, 0, jst)
	yesterday := github.Event{Type: github.EventCommented, Actor: "alice", At: time.Date(2026, 11, 19, 23, 59, 0, 0, jst)}
	updated := github.Event{Type: github.EventUpdated, At: timeAt(14, 0)}
	b := timeline.Batch{
		CheckedAt: timeAt(0, 3),
		Entries:   []timeline.Entry{entry(updated), entry(yesterday)},
	}
	got := ansi.Strip(RenderBatches([]timeline.Batch{{CheckedAt: prev}, b}, 0, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 11/20 00:03 ---",
		// An EventUpdated by an unknown actor shows the actor as "-"
		"o/r PR#7 Add feature",
		"  14:00 updated -",
		"o/r PR#7 Add feature",
		"  11/19 23:59 commented alice",
		"",
		"--- 23:58 ---", // the oldest Batch has no date to compare with, so no date is shown
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_SameMinuteEventsNewestFirstAndEmptyTargetOmitted(t *testing.T) {
	requested := ev(github.EventReviewRequested, "alice", 13, 0) // requested reviewer not fetched (empty Target)
	assigned := ev(github.EventAssigned, "alice", 13, 0)
	assigned.Target = "alice"
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entry(requested, assigned)},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me"}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  13:00 assigned alice → alice",
		"  13:00 review requested alice",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_TruncatesToWidth(t *testing.T) {
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entry()}}
	for _, line := range strings.Split(renderBatch(b, RenderOptions{Viewer: "me", Width: 12}), "\n") {
		if w := ansi.StringWidth(line); w > 12 {
			t.Errorf("line %q width = %d, want <= 12", ansi.Strip(line), w)
		}
	}
}

const itemURL = "https://github.com/o/r/pull/7"

func entryWithURL(events ...github.Event) timeline.Entry {
	e := entry(events...)
	e.Item.URL = itemURL
	return e
}

func TestRenderBatches_ShowURLAddsURLLineUnderHeader(t *testing.T) {
	noURL := entry(ev(github.EventCommented, "bob", 13, 55))
	noURL.Item.Number = 8
	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entryWithURL(ev(github.EventApproved, "alice", 14, 0)), noURL},
	}
	got := ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me", ShowURL: true}))
	want := strings.Join([]string{
		"--- 14:05 ---",
		"o/r PR#7 Add feature",
		"  " + itemURL,
		"  14:00 approved alice",
		"o/r PR#8 Add feature", // no URL line for an item whose URL could not be fetched
		"  13:55 commented bob",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_WithoutShowURLHasNoURLLine(t *testing.T) {
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entryWithURL()}}
	if got := renderBatch(b, RenderOptions{Viewer: "me"}); strings.Contains(got, itemURL) {
		t.Errorf("RenderBatches contains the URL without ShowURL:\n%q", got)
	}
}

// splitHyperlink splits line into the parts before, inside, and after the link to url.
// ok is false if there is no link or it is not closed.
func splitHyperlink(line, url string) (before, inside, after string, ok bool) {
	before, rest, found := strings.Cut(line, ansi.SetHyperlink(url))
	if !found {
		return "", "", "", false
	}
	inside, after, found = strings.Cut(rest, ansi.ResetHyperlink())
	return before, inside, after, found
}

func TestRenderBatches_HyperlinksRepoAndNumber(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"others acted", "alice"},
		// A header with only the viewer's own actions is drained of color and made faint, so check
		// that the link survives anyway
		{"only viewer acted", "me"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := timeline.Batch{
				CheckedAt: timeAt(14, 5),
				Entries:   []timeline.Entry{entryWithURL(ev(github.EventCommented, tc.actor, 14, 0))},
			}
			lines := strings.Split(renderBatch(b, RenderOptions{Viewer: "me", ShowURL: true, IsTUI: true}), "\n")

			before, inside, after, ok := splitHyperlink(lines[1], itemURL)
			if !ok || ansi.Strip(before) != "▐ ● " || ansi.Strip(inside) != "o/r PR#7" || ansi.Strip(after) != " Add feature" {
				t.Errorf("header %q: want only %q linked to %s", lines[1], "o/r PR#7", itemURL)
			}
			// On the URL line, only the URL itself is linked, not the gutter or the indent
			before, inside, after, ok = splitHyperlink(lines[2], itemURL)
			if !ok || ansi.Strip(before) != "▐ │ "+eventIndent || ansi.Strip(inside) != itemURL || after != "" {
				t.Errorf("URL line %q: want only the URL linked", lines[2])
			}
			if event := lines[3]; strings.Contains(event, "\x1b]8;") {
				t.Errorf("event line %q has a hyperlink", event)
			}
		})
	}
}

// underlineSGR matches an SGR that includes underline. lipgloss emits underline combined with
// color and bold in a single SGR (such as \x1b[1;4;38;5;42m).
var underlineSGR = regexp.MustCompile(`\x1b\[(?:[0-9:]*;)*4(?:;[0-9:]*)*m`)

func TestRenderBatches_LinkedTextIsUnderlined(t *testing.T) {
	// The test environment is set up to emit no color, which also suppresses underlines, so
	// switch to emitting color
	useANSI256(t)

	b := timeline.Batch{
		CheckedAt: timeAt(14, 5),
		Entries:   []timeline.Entry{entryWithURL(ev(github.EventApproved, "alice", 14, 0))},
	}
	linked := strings.Split(renderBatch(b, RenderOptions{Viewer: "me", ShowURL: true, IsTUI: true}), "\n")
	for _, line := range linked[1:3] { // the header line and the URL line
		_, inside, after, ok := splitHyperlink(line, itemURL)
		if !ok || !underlineSGR.MatchString(inside) {
			t.Errorf("linked part of %q is not underlined", line)
		}
		// Text outside the link, such as the header's title, is not underlined
		if underlineSGR.MatchString(after) {
			t.Errorf("text after the link in %q is underlined", line)
		}
	}
	if event := linked[3]; underlineSGR.MatchString(event) {
		t.Errorf("event line %q is underlined", event)
	}

	// When nothing is linked, as in -dump, nothing is underlined either
	for _, line := range strings.Split(renderBatch(b, RenderOptions{Viewer: "me", ShowURL: true}), "\n") {
		if underlineSGR.MatchString(line) {
			t.Errorf("line %q is underlined without IsTUI", line)
		}
	}
}

func TestRenderBatches_NoHyperlinksUnlessRequested(t *testing.T) {
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entryWithURL()}}
	// No escape sequences are mixed into the -dump output
	if got := renderBatch(b, RenderOptions{Viewer: "me", ShowURL: true}); strings.Contains(got, "\x1b]8;") {
		t.Errorf("RenderBatches has a hyperlink without IsTUI:\n%q", got)
	}
}

func TestRenderBatches_TruncatedHeaderKeepsHyperlinkClosed(t *testing.T) {
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entryWithURL()}}
	got := RenderBatches([]timeline.Batch{b}, 1, RenderOptions{Viewer: "me", Width: 12, IsTUI: true})
	// Truncating to the 8 columns left after the 4-column gutter cuts in the middle of the link
	// ("o/r PR#…")
	header := strings.Split(got, "\n")[1]
	if _, _, _, ok := splitHyperlink(header, itemURL); !ok {
		t.Errorf("truncated header %q does not keep the hyperlink closed", header)
	}
}

func batchAt(hh, mm int) timeline.Batch {
	return timeline.Batch{
		CheckedAt: timeAt(hh, mm),
		Entries:   []timeline.Entry{entry(ev(github.EventCommented, "alice", hh, mm-1))},
	}
}

func TestRenderBatches_NewestBatchOnTop(t *testing.T) {
	got := ansi.Strip(RenderBatches([]timeline.Batch{batchAt(11, 45), batchAt(11, 50)}, 0, RenderOptions{Viewer: "me", IsTUI: true}))
	second := strings.Index(got, "--- 11:45 ---")
	if !strings.HasPrefix(got, "▐ --- 11:50 ---") || second < 0 {
		t.Errorf("want 11:50 block first, got\n%s", got)
	}
}

func TestRenderBatches_GraphAndUnreadMarkerAtLeftEdge(t *testing.T) {
	newer := batchAt(11, 50)
	issue := entry(ev(github.EventCommented, "bob", 11, 47))
	issue.Item.Kind = github.KindIssue
	issue.Item.Number = 8
	issue.Item.Title = "Bug"
	newer.Entries = append(newer.Entries, issue)

	got := ansi.Strip(RenderBatches([]timeline.Batch{batchAt(11, 45), newer}, 1, RenderOptions{Viewer: "me", IsTUI: true}))
	want := strings.Join([]string{
		// The separator line starts at the column of the dot and rule, not in the column of the
		// new-event marker
		"▐ --- 11:50 ---",
		"▐ ● o/r PR#7 Add feature",
		"▐ │   11:49 commented alice",
		"▐ ● o/r IS#8 Bug",
		"▐ │   11:47 commented bob",
		"",
		"  --- 11:45 ---",
		"  ● o/r PR#7 Add feature",
		"  │   11:44 commented alice",
	}, "\n")
	if got != want {
		t.Errorf("RenderBatches =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderBatches_TruncatesIncludingMarker(t *testing.T) {
	for _, width := range []int{1, 12} {
		for _, line := range strings.Split(RenderBatches([]timeline.Batch{batchAt(11, 45)}, 0, RenderOptions{Viewer: "me", Width: width, IsTUI: true}), "\n") {
			// On extremely narrow terminals, 1 column of body text (the ellipsis) is kept in
			// addition to the 4-column gutter, so allow up to that much
			if w := ansi.StringWidth(line); w > max(width, 5) {
				t.Errorf("width %d: line %q width = %d", width, ansi.Strip(line), w)
			}
		}
	}
}

func TestBatchRenderCache_RendersOnlyNewBatches(t *testing.T) {
	opts := RenderOptions{Viewer: "me", IsTUI: true}
	var c batchRenderCache
	c.render([]timeline.Batch{batchAt(11, 45)}, 0, opts, nil)

	// Use a Batch whose contents were replaced to check that an already rendered Batch's
	// contents are not re-examined
	changed := batchAt(11, 45)
	changed.Entries[0].Item.Title = "Changed"
	added := batchAt(11, 50)
	added.Entries[0].Item.Title = "Added"
	got := ansi.Strip(c.render([]timeline.Batch{changed, added}, 0, opts, nil))

	if !strings.Contains(got, "Added") {
		t.Errorf("new batch not rendered:\n%s", got)
	}
	if strings.Contains(got, "Changed") || !strings.Contains(got, "Add feature") {
		t.Errorf("rendered batch was rendered again:\n%s", got)
	}
}

func TestBatchRenderCache_KeepsRenderedBatchesOnResizeAndMarkRead(t *testing.T) {
	opts := RenderOptions{Viewer: "me", Width: 80, IsTUI: true}
	var c batchRenderCache
	c.render([]timeline.Batch{batchAt(11, 45)}, 0, opts, nil)

	// Use a Batch whose contents were replaced to check that an already rendered Batch's
	// contents are not re-examined
	changed := batchAt(11, 45)
	changed.Entries[0].Item.Title = "Changed"
	batches := []timeline.Batch{changed}

	narrow := opts
	narrow.Width = 12
	resized := c.render(batches, 0, narrow, nil)
	if got := ansi.Strip(resized); strings.Contains(got, "Changed") {
		t.Errorf("rendered batch was rendered again on resize:\n%s", got)
	}
	for _, line := range strings.Split(resized, "\n") {
		if w := ansi.StringWidth(line); w > narrow.Width {
			t.Errorf("line %q width = %d, want <= %d after resize", ansi.Strip(line), w, narrow.Width)
		}
	}

	read := ansi.Strip(c.render(batches, 1, opts, nil))
	if strings.Contains(read, "Changed") {
		t.Errorf("rendered batch was rendered again on mark read:\n%s", read)
	}
	if strings.Contains(read, unreadMarker) {
		t.Errorf("unread marker remains after mark read:\n%s", read)
	}
}

func TestRenderBatches_ViewerEventLineIsOnlyFaint(t *testing.T) {
	// The test environment is set up to emit no color, so switch to emitting color
	useANSI256(t)

	request := ev(github.EventReviewRequested, "me", 14, 0)
	request.Target = "alice"
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entry(request)}}
	event := strings.Split(renderBatch(b, RenderOptions{Viewer: "me"}), "\n")[2]
	// No separate colors for the time, action, and user; the whole line is wrapped in one faint
	if want := faintStyle.Render("  14:00 review requested me → alice"); event != want {
		t.Errorf("viewer's event line = %q, want %q", event, want)
	}
}

func TestRenderBatches_BotIconOnlyInTUI(t *testing.T) {
	comment := ev(github.EventCommented, "renovate", 14, 0)
	comment.IsActorBot = true
	b := timeline.Batch{CheckedAt: timeAt(14, 5), Entries: []timeline.Entry{entry(comment, ev(github.EventApproved, "alice", 14, 1))}}
	tests := []struct {
		name  string
		isTUI bool
		want  []string
	}{
		{"TUI", true, []string{"▐ │   14:01 approved alice", "▐ │   14:00 commented 🤖renovate"}},
		// The -dump output format is unchanged
		{"dump", false, []string{"  14:01 approved alice", "  14:00 commented renovate"}},
	}
	for _, tt := range tests {
		lines := strings.Split(ansi.Strip(renderBatch(b, RenderOptions{Viewer: "me", IsTUI: tt.isTUI})), "\n")
		if got := lines[2:]; strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
			t.Errorf("%s: event lines =\n%s\nwant\n%s", tt.name, strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
		}
	}
}

func TestBatchRenderCache_MatchesUncachedRenderWhenReadStateOrOptionsChange(t *testing.T) {
	batches := []timeline.Batch{batchAt(11, 40), batchAt(11, 45), batchAt(11, 50)}
	steps := []struct {
		name      string
		readCount int
		opts      RenderOptions
	}{
		{"all unread", 0, RenderOptions{Viewer: "me", Width: 80, IsTUI: true}},
		{"marked read", 3, RenderOptions{Viewer: "me", Width: 80, IsTUI: true}},
		{"resized", 3, RenderOptions{Viewer: "me", Width: 20, IsTUI: true}},
		{"URL shown", 3, RenderOptions{Viewer: "me", Width: 20, ShowURL: true, IsTUI: true}},
	}
	var c batchRenderCache
	for _, s := range steps {
		got := c.render(batches, s.readCount, s.opts, nil)
		if want := RenderBatches(batches, s.readCount, s.opts); got != want {
			t.Errorf("%s: cached render =\n%s\nwant\n%s", s.name, got, want)
		}
	}
}

// itemEntry is entry for PR #number in state state.
func itemEntry(number int, state string, events ...github.Event) timeline.Entry {
	e := entry(events...)
	e.Item.Number = number
	e.Item.Title = fmt.Sprintf("PR %d", number)
	e.Item.State = state
	return e
}

func TestFinishedItemKeys_UsesStateInNewestBatch(t *testing.T) {
	batches := []timeline.Batch{
		{CheckedAt: timeAt(11, 40), Entries: []timeline.Entry{
			itemEntry(1, "OPEN", ev(github.EventCommented, "alice", 11, 39)),
			itemEntry(2, "MERGED", ev(github.EventMerged, "alice", 11, 39)),
		}},
		{CheckedAt: timeAt(11, 45), Entries: []timeline.Entry{
			itemEntry(1, "CLOSED", ev(github.EventClosed, "alice", 11, 44)),
			itemEntry(2, "OPEN", ev(github.EventReopened, "alice", 11, 44)),
		}},
	}
	got := finishedItemKeys(batches)
	if !got["o/r#1"] || got["o/r#2"] {
		t.Errorf("finishedItemKeys = %v, want o/r#1 finished and o/r#2 not", got)
	}
}

func TestBatchRenderCache_HidesEntriesAndEmptyBatches(t *testing.T) {
	batches := []timeline.Batch{
		{CheckedAt: timeAt(11, 40), Entries: []timeline.Entry{
			itemEntry(1, "OPEN", ev(github.EventCommented, "alice", 11, 39)),
		}},
		{CheckedAt: timeAt(11, 45), Entries: []timeline.Entry{
			itemEntry(2, "OPEN", ev(github.EventCommented, "bob", 11, 44)),
			itemEntry(1, "MERGED", ev(github.EventMerged, "alice", 11, 43)),
		}},
		{CheckedAt: timeAt(11, 50), Entries: []timeline.Entry{
			itemEntry(1, "MERGED", ev(github.EventCommented, "carol", 11, 49)),
		}},
	}
	var c batchRenderCache
	got := ansi.Strip(c.render(batches, 0, RenderOptions{Viewer: "me"}, finishedItemKeys(batches)))
	want := strings.Join([]string{
		"--- 11:45 ---",
		"o/r PR#2 PR 2",
		"  11:44 commented bob",
	}, "\n")
	if got != want {
		t.Errorf("render =\n%s\nwant\n%s", got, want)
	}

	if got := c.render(batches[2:], 0, RenderOptions{Viewer: "me"}, finishedItemKeys(batches)); got != "" {
		t.Errorf("render with every entry hidden = %q, want empty", got)
	}
}

func TestBatchRenderCache_SeparatorDateFollowsShownOlderBatch(t *testing.T) {
	batches := []timeline.Batch{
		{CheckedAt: timeAt(-1, 50), Entries: []timeline.Entry{itemEntry(1, "OPEN", ev(github.EventCommented, "alice", -1, 49))}},
		{CheckedAt: timeAt(0, 10), Entries: []timeline.Entry{itemEntry(2, "CLOSED", ev(github.EventClosed, "alice", 0, 9))}},
		{CheckedAt: timeAt(0, 20), Entries: []timeline.Entry{itemEntry(1, "OPEN", ev(github.EventCommented, "alice", 0, 19))}},
	}
	var c batchRenderCache
	got := ansi.Strip(c.render(batches, 0, RenderOptions{Viewer: "me"}, finishedItemKeys(batches)))
	// The 00:10 Batch that crossed midnight is hidden, so the 00:20 one shows the date instead
	if first, _, _ := strings.Cut(got, "\n"); first != "--- 11/20 00:20 ---" {
		t.Errorf("first line = %q, want the separator with the date", first)
	}
}

// useANSI256 makes lipgloss emit 256 colors for the duration of the test, because the test
// environment is set up to emit no color, making color, underline, and reverse video
// indistinguishable.
func useANSI256(t *testing.T) {
	t.Helper()
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	t.Cleanup(func() { lipgloss.SetColorProfile(prevProfile) })
}

// openPR creates an open PR in o/r authored by the viewer.
func openPR(number int, title string, updatedAt time.Time) github.OpenPullRequest {
	item := entry().Item
	item.Number, item.Title, item.UpdatedAt = number, title, updatedAt
	item.URL = fmt.Sprintf("https://github.com/o/r/pull/%d", number)
	return github.OpenPullRequest{Item: item, Involvement: github.InvolvementAuthor}
}

// involvedPR is openPR with the reason it is listed changed to involvement.
func involvedPR(number int, updatedAt time.Time, involvement github.Involvement) github.OpenPullRequest {
	pr := openPR(number, fmt.Sprintf("PR %d", number), updatedAt)
	pr.Involvement = involvement
	return pr
}

// openPullRequestsOf creates a list in which only items were hit.
func openPullRequestsOf(items ...github.OpenPullRequest) github.OpenPullRequests {
	return github.OpenPullRequests{TotalCount: len(items), Items: items}
}

// renderListAt1405 renders prs fetched at 14:05, relative to that same 14:05.
func renderListAt1405(prs github.OpenPullRequests, opts RenderOptions) string {
	return renderOpenPullRequests(openPullRequestList{prs: prs, checkedAt: timeAt(14, 5), now: timeAt(14, 5)}, opts)
}

func TestRenderOpenPullRequests_AlignsTimeAndReasonColumns(t *testing.T) {
	prs := openPullRequestsOf(
		involvedPR(4, timeAt(14, 3), github.InvolvementAuthor),
		involvedPR(3, timeAt(-1, 59), github.InvolvementReviewRequested), // previous day 23:59, same month
		involvedPR(2, time.Date(2026, 10, 2, 9, 0, 0, 0, jst), github.InvolvementAssigned),
		involvedPR(1, time.Date(2025, 12, 30, 9, 0, 0, 0, jst), github.InvolvementReviewed),
	)
	got := ansi.Strip(renderListAt1405(prs, RenderOptions{}))
	want := strings.Join([]string{
		"4 open pull requests · as of 14:05",
		"        14:03  yours      o/r PR#4 PR 4",
		"  11/19 23:59  requested  o/r PR#3 PR 3",
		"        10/02  assigned   o/r PR#2 PR 2",
		"   2025/12/30  reviewed   o/r PR#1 PR 1",
	}, "\n")
	if got != want {
		t.Errorf("renderOpenPullRequests =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderOpenPullRequests_LabelsTeamAndUnknownReasons(t *testing.T) {
	prs := openPullRequestsOf(
		involvedPR(2, timeAt(14, 0), github.InvolvementTeamReviewRequested),
		involvedPR(1, timeAt(14, 0), github.InvolvementUnknown),
	)
	lines := strings.Split(ansi.Strip(renderListAt1405(prs, RenderOptions{})), "\n")
	for i, want := range map[int]string{1: "  team       ", 2: "  involved   "} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %q does not contain %q", lines[i], want)
		}
	}
}

func TestRenderOpenPullRequests_HighlightsReviewRequested(t *testing.T) {
	useANSI256(t)
	prs := openPullRequestsOf(
		involvedPR(2, timeAt(14, 0), github.InvolvementReviewRequested),
		involvedPR(1, timeAt(14, 0), github.InvolvementReviewed),
	)
	lines := strings.Split(renderListAt1405(prs, RenderOptions{}), "\n")
	if want := actionStyle.Render("requested"); !strings.Contains(lines[1], want) {
		t.Errorf("line %q does not color requested like an action %q", lines[1], want)
	}
	if want := faintStyle.Render("reviewed "); !strings.Contains(lines[2], want) {
		t.Errorf("line %q does not dim reviewed %q", lines[2], want)
	}
}

func TestRenderOpenPullRequests_HighlightsTeamRequestOnlyUntilSomeoneReviews(t *testing.T) {
	useANSI256(t)
	reviewed := involvedPR(1, timeAt(14, 0), github.InvolvementTeamReviewRequested)
	reviewed.HasHumanReview = true
	prs := openPullRequestsOf(
		involvedPR(2, timeAt(14, 0), github.InvolvementTeamReviewRequested),
		reviewed,
	)
	lines := strings.Split(renderListAt1405(prs, RenderOptions{}), "\n")
	label := fmt.Sprintf("%-*s", involvementLabelWidth, "team")
	if want := actionStyle.Render(label); !strings.Contains(lines[1], want) {
		t.Errorf("line %q does not color an unreviewed team request like requested %q", lines[1], want)
	}
	if want := faintStyle.Render(label); !strings.Contains(lines[2], want) {
		t.Errorf("line %q does not dim a team request someone has reviewed %q", lines[2], want)
	}
}

func TestRenderOpenPullRequests_AwaitingOnlyShowsHighlightedPRs(t *testing.T) {
	reviewedTeam := involvedPR(1, timeAt(13, 0), github.InvolvementTeamReviewRequested)
	reviewedTeam.HasHumanReview = true
	prs := openPullRequestsOf(
		involvedPR(5, timeAt(14, 0), github.InvolvementAuthor),
		involvedPR(4, timeAt(14, 0), github.InvolvementReviewRequested),
		involvedPR(3, timeAt(14, 0), github.InvolvementReviewed),
		involvedPR(2, timeAt(14, 0), github.InvolvementTeamReviewRequested),
		reviewedTeam,
	)
	list := openPullRequestList{prs: prs, checkedAt: timeAt(14, 5), now: timeAt(14, 5), isAwaitingOnly: true}
	got := ansi.Strip(renderOpenPullRequests(list, RenderOptions{}))
	want := strings.Join([]string{
		"2 of 5 open pull requests awaiting review · as of 14:05",
		"        14:00  requested  o/r PR#4 PR 4",
		"        14:00  team       o/r PR#2 PR 2",
	}, "\n")
	if got != want {
		t.Errorf("renderOpenPullRequests =\n%s\nwant\n%s", got, want)
	}
	if len(prs.Items) != 5 {
		t.Errorf("renderOpenPullRequests changed the fetched list to %d items", len(prs.Items))
	}
}

func TestRenderOpenPullRequests_AwaitingOnlyHeading(t *testing.T) {
	tests := []struct {
		prs  github.OpenPullRequests
		want string
	}{
		{github.OpenPullRequests{}, "No open pull requests · as of 14:05"},
		{openPullRequestsOf(openPR(1, "Mine", timeAt(14, 0))), "0 of 1 open pull request awaiting review · as of 14:05"},
	}
	for _, tt := range tests {
		list := openPullRequestList{prs: tt.prs, checkedAt: timeAt(14, 5), now: timeAt(14, 5), isAwaitingOnly: true}
		if got := ansi.Strip(renderOpenPullRequests(list, RenderOptions{})); got != tt.want {
			t.Errorf("renderOpenPullRequests = %q, want %q", got, tt.want)
		}
	}
}

func TestRenderOpenPullRequests_SingularHeading(t *testing.T) {
	got := ansi.Strip(renderListAt1405(openPullRequestsOf(openPR(1, "Only", timeAt(14, 0))), RenderOptions{}))
	if first, _, _ := strings.Cut(got, "\n"); first != "1 open pull request · as of 14:05" {
		t.Errorf("first line = %q, want %q", first, "1 open pull request · as of 14:05")
	}
}

func TestRenderOpenPullRequests_Empty(t *testing.T) {
	got := ansi.Strip(renderListAt1405(github.OpenPullRequests{}, RenderOptions{}))
	if want := "No open pull requests · as of 14:05"; got != want {
		t.Errorf("renderOpenPullRequests = %q, want %q", got, want)
	}
}

func TestRenderOpenPullRequests_AsOfHasDateOnAnotherDay(t *testing.T) {
	list := openPullRequestList{prs: openPullRequestsOf(openPR(1, "Only", timeAt(-2, 0))), checkedAt: timeAt(-1, 0), now: timeAt(8, 0)}
	got := ansi.Strip(renderOpenPullRequests(list, RenderOptions{}))
	if first, _, _ := strings.Cut(got, "\n"); first != "1 open pull request · as of 11/19 23:00" {
		t.Errorf("first line = %q, want the date of the fetch on another day", first)
	}
}

func TestRenderOpenPullRequests_ShowsMoreWhenTruncated(t *testing.T) {
	prs := github.OpenPullRequests{TotalCount: 54}
	for i := range github.MaxOpenPullRequests {
		prs.Items = append(prs.Items, openPR(i+1, "PR", timeAt(14, 0)))
	}
	lines := strings.Split(ansi.Strip(renderListAt1405(prs, RenderOptions{})), "\n")
	if first := lines[0]; first != "54 open pull requests · as of 14:05" {
		t.Errorf("first line = %q, want %q", first, "54 open pull requests · as of 14:05")
	}
	if last := lines[len(lines)-1]; last != "  and 4 more" {
		t.Errorf("last line = %q, want %q", last, "  and 4 more")
	}
}

func TestRenderOpenPullRequests_ShowsUnreadableApartFromMore(t *testing.T) {
	prs := github.OpenPullRequests{
		TotalCount:    3,
		Items:         []github.OpenPullRequest{openPR(1, "Only", timeAt(14, 0))},
		NumUnreadable: 2,
		PartialErrors: []string{"Resource protected by organization SAML enforcement."},
	}
	got := ansi.Strip(renderListAt1405(prs, RenderOptions{}))
	want := strings.Join([]string{
		"3 open pull requests · as of 14:05",
		"2 could not be read: Resource protected by organization SAML enforcement.",
		"        14:00  yours      o/r PR#1 Only",
	}, "\n")
	if got != want {
		t.Errorf("renderOpenPullRequests =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderOpenPullRequests_ShowsUpdateError(t *testing.T) {
	list := openPullRequestList{
		prs:       openPullRequestsOf(openPR(1, "Only", timeAt(14, 0))),
		checkedAt: timeAt(14, 5), now: timeAt(14, 10),
		updateErr: errors.New("gh api:\nHTTP 502"),
	}
	lines := strings.Split(ansi.Strip(renderOpenPullRequests(list, RenderOptions{})), "\n")
	if got, want := lines[1], "could not update: gh api: HTTP 502"; got != want {
		t.Errorf("line after the heading = %q, want %q", got, want)
	}
}

func TestRenderOpenPullRequests_ShowURL(t *testing.T) {
	got := ansi.Strip(renderListAt1405(openPullRequestsOf(openPR(1, "Only", timeAt(14, 0))), RenderOptions{ShowURL: true}))
	want := strings.Join([]string{
		"1 open pull request · as of 14:05",
		"        14:00  yours      o/r PR#1 Only",
		"                          https://github.com/o/r/pull/1", // aligned with the header's start
	}, "\n")
	if got != want {
		t.Errorf("renderOpenPullRequests =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderOpenPullRequests_HyperlinksOnlyInTUI(t *testing.T) {
	prs := openPullRequestsOf(openPR(1, "Only", timeAt(14, 0)))
	url := prs.Items[0].URL

	lines := strings.Split(renderListAt1405(prs, RenderOptions{IsTUI: true}), "\n")
	before, inside, after, ok := splitHyperlink(lines[1], url)
	if !ok || ansi.Strip(before) != "        14:00  yours      " || ansi.Strip(inside) != "o/r PR#1" || ansi.Strip(after) != " Only" {
		t.Errorf("line %q: want only %q linked to %s", lines[1], "o/r PR#1", url)
	}
	if got := renderListAt1405(prs, RenderOptions{}); strings.Contains(got, "\x1b]8;") {
		t.Errorf("renderOpenPullRequests has a hyperlink without IsTUI:\n%q", got)
	}
}

func TestRenderOpenPullRequests_TitleIsNotFaint(t *testing.T) {
	useANSI256(t)
	line := strings.Split(renderListAt1405(openPullRequestsOf(openPR(1, "Mine", timeAt(14, 0))), RenderOptions{}), "\n")[1]
	if want := textStyle.Render("Mine"); !strings.HasSuffix(line, want) {
		t.Errorf("line %q does not end with the title in the title color %q", line, want)
	}
}

func TestRenderOpenPullRequests_DraftHeaderIsGray(t *testing.T) {
	useANSI256(t)
	draft := openPR(1, "Draft", timeAt(14, 0))
	draft.IsDraft = true
	prs := openPullRequestsOf(draft)
	line := strings.Split(renderListAt1405(prs, RenderOptions{}), "\n")[1]
	if want := draftStyle.Render("Draft"); !strings.HasSuffix(line, want) {
		t.Errorf("line %q does not end with the draft title in gray %q", line, want)
	}
	if want := draftStyle.Render("o/r"); !strings.Contains(line, want) {
		t.Errorf("line %q does not have the draft repository in gray %q", line, want)
	}

	// When linked, it is still grayed out while keeping the underline
	linked := strings.Split(renderListAt1405(prs, RenderOptions{IsTUI: true}), "\n")[1]
	if want := draftStyle.Underline(true).Render("o/r"); !strings.Contains(linked, want) {
		t.Errorf("line %q does not have the linked draft repository in gray %q", linked, want)
	}
}

func TestRenderOpenPullRequests_TruncatesToWidth(t *testing.T) {
	prs := github.OpenPullRequests{TotalCount: 60, Items: []github.OpenPullRequest{openPR(1, "A rather long title", timeAt(14, 0))}}
	for _, line := range strings.Split(renderListAt1405(prs, RenderOptions{Width: 20, ShowURL: true}), "\n") {
		if w := ansi.StringWidth(line); w > 20 {
			t.Errorf("line %q width = %d, want <= 20", ansi.Strip(line), w)
		}
	}
}

func TestFormatUpdatedAt_UpdateAfterTheFetchStartedIsClock(t *testing.T) {
	// The fetch started at 23:59:59 on the last day of the month, and the item was updated on the
	// 1st of the next month before the response arrived
	now := time.Date(2026, 11, 30, 23, 59, 59, 0, jst)
	if got := formatUpdatedAt(time.Date(2026, 12, 1, 0, 0, 2, 0, jst), now); got != "00:00" {
		t.Errorf("formatUpdatedAt = %q, want %q (just updated)", got, "00:00")
	}
}
