package timeline

import (
	"testing"
	"time"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
)

var base = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func at(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }

func pr(number int, updatedMin int, events ...github.Event) github.Item {
	return github.Item{Kind: github.KindPullRequest, Repo: "o/r", Number: number, UpdatedAt: at(updatedMin), Events: events}
}

func comment(id, actor string, min int) github.Event {
	return github.Event{ID: id, Type: github.EventCommented, Actor: actor, At: at(min)}
}

func commit(oid string, committedMin int) github.Event {
	return github.Event{ID: oid, Type: github.EventCommitted, Actor: "me", At: at(committedMin)}
}

func eventIDs(events []github.Event) []string {
	var ids []string
	for _, ev := range events {
		ids = append(ids, ev.ID)
	}
	return ids
}

func TestTrackerSince_FirstPollUsesFirstSinceThenOverlap(t *testing.T) {
	tr := NewTracker(base.Add(-24 * time.Hour))
	if got, want := tr.Since(), base.Add(-24*time.Hour); !got.Equal(want) {
		t.Errorf("first Since = %v, want %v", got, want)
	}
	tr.Apply(tr.StartPoll(base), nil)
	if got, want := tr.Since(), base.Add(-searchLagOverlap); !got.Equal(want) {
		t.Errorf("second Since = %v, want last start minus overlap %v", got, want)
	}
}

func TestTrackerSince_StaysAtFirstSinceUntilPollSucceeds(t *testing.T) {
	tr := NewTracker(at(-30))
	// Apply is not called when the first poll fails. The start does not move however many times
	// it is retried
	for range 3 {
		if got := tr.Since(); !got.Equal(at(-30)) {
			t.Fatalf("Since before the first success = %v, want %v", got, at(-30))
		}
	}
}

func TestTrackerSince_NeverBeforeFirstSince(t *testing.T) {
	// Started with a window shorter than searchLagOverlap, such as -since 5m
	tr := NewTracker(at(-5))
	tr.Apply(tr.StartPoll(at(0)), nil)
	if got := tr.Since(); !got.Equal(at(-5)) {
		t.Errorf("second Since = %v, want the first since %v (not %v)", got, at(-5), base.Add(-searchLagOverlap))
	}
}

func TestTrackerSince_TruncatedToSeconds(t *testing.T) {
	tr := NewTracker(base.Add(1500 * time.Millisecond))
	if got, want := tr.Since(), base.Add(time.Second); !got.Equal(want) {
		t.Errorf("first Since = %v, want %v", got, want)
	}
	tr.Apply(tr.StartPoll(at(20).Add(300*time.Millisecond)), nil)
	if got, want := tr.Since(), at(10); !got.Equal(want) {
		t.Errorf("second Since = %v, want %v", got, want)
	}
}

func TestTrackerApply_NewItemShowsEventInSameSecondAsSince(t *testing.T) {
	// The search gets the start truncated to seconds, 12:00:00, and returns a PR commented on at
	// 12:00:00
	tr := NewTracker(base.Add(500 * time.Millisecond))
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 0, comment("c1", "alice", 0))})
	if len(batch.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(batch.Entries))
	}
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "c1" {
		t.Errorf("event IDs = %v, want [c1] (not an update without events)", got)
	}
}

func TestTrackerApply_SkipsAlreadyShownUpdates(t *testing.T) {
	tr := NewTracker(at(-60))
	first := tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})
	if len(first.Entries) != 1 {
		t.Fatalf("first batch entries = %d, want 1", len(first.Entries))
	}

	// The search ranges overlap, and the same PR comes back again
	second := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})
	if len(second.Entries) != 0 {
		t.Errorf("second batch entries = %d, want 0 (already shown)", len(second.Entries))
	}
}

func TestTrackerApply_ShowsOnlyUnshownEvents(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, comment("c1", "alice", -10), comment("c2", "bob", 3))})
	if len(batch.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(batch.Entries))
	}
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "c2" {
		t.Errorf("event IDs = %v, want only bob's new comment c2", got)
	}
}

func TestTrackerApply_EntryDoesNotKeepFetchedEvents(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, comment("c1", "alice", -10), comment("c2", "bob", 3))})
	if len(batch.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(batch.Entries))
	}
	// The Entry kept in history does not hold fetched events, including c1, which is not shown
	if got := batch.Entries[0].Item.Events; got != nil {
		t.Errorf("Item.Events = %v, want nil", eventIDs(got))
	}
}

func TestTrackerApply_ShowsCommitPushedLaterToSeenItem(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	// A commit made locally at 10:00 was pushed at 12:20. Client replaces the commit's time with
	// the push time.
	batch := tr.Apply(tr.StartPoll(at(25)), []github.Item{pr(1, 20, comment("c1", "alice", -10), commit("abc", 20))})
	if len(batch.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(batch.Entries))
	}
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "abc" {
		t.Errorf("event IDs = %v, want [abc]", got)
	}
}

func TestTrackerApply_IgnoresOldCommitShiftedIntoFetchedRangeBySquash(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, commit("c2", -5), commit("c3", -5))})

	// c2 and c3 were squashed into d and force-pushed, so c1, pushed at 10:00, entered the latest
	// events that are fetched.
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, commit("c1", -120), commit("d", 3))})
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "d" {
		t.Errorf("event IDs = %v, want only d (c1 was pushed before the item was first seen)", got)
	}
}

// pushTimeUnknownCommit is a commit whose time was not replaced with the push time and is still
// its committedDate.
func pushTimeUnknownCommit(oid string, committedMin int) github.Event {
	ev := commit(oid, committedMin)
	ev.IsPushTimeUnknown = true
	return ev
}

func TestTrackerApply_ShowsCommitOnceItsPushTimeIsKnown(t *testing.T) {
	tr := NewTracker(at(-60))
	// The push could not be fetched, and the 10:00 committedDate is before the start, so it is
	// not shown.
	first := tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, pushTimeUnknownCommit("abc", -120), comment("c1", "alice", -3))})
	if got := eventIDs(first.Entries[0].Events); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("first event IDs = %v, want only c1", got)
	}

	// The next poll fetched the push and found it was pushed at 11:55.
	second := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, -5, commit("abc", -5), comment("c1", "alice", -3))})
	if len(second.Entries) != 1 {
		t.Fatalf("second entries = %d, want 1", len(second.Entries))
	}
	if got := eventIDs(second.Entries[0].Events); len(got) != 1 || got[0] != "abc" {
		t.Errorf("second event IDs = %v, want [abc]", got)
	}
}

func TestTrackerApply_RemembersShownCommitWithUnknownPushTime(t *testing.T) {
	tr := NewTracker(at(-60))
	// The push could not be fetched, but the committedDate is at or after the start, so it is
	// shown.
	first := tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, pushTimeUnknownCommit("abc", -5))})
	if got := eventIDs(first.Entries[0].Events); len(got) != 1 || got[0] != "abc" {
		t.Fatalf("first event IDs = %v, want [abc]", got)
	}

	second := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, -5, pushTimeUnknownCommit("abc", -5))})
	if len(second.Entries) != 0 {
		t.Errorf("second entries = %+v, want none (abc was already shown)", second.Entries)
	}
}

// isUpdatedOnlyAt reports whether events is only an EventUpdated that happened at at, by an
// unknown actor.
func isUpdatedOnlyAt(events []github.Event, at time.Time) bool {
	return len(events) == 1 && events[0].Type == github.EventUpdated && events[0].Actor == "" && events[0].At.Equal(at)
}

func TestTrackerApply_ShowsUpdateWithoutNewEventsAsUpdatedEvent(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	// Only updatedAt advanced, due to an operation that is not fetched, such as a title edit
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, comment("c1", "alice", -10))})
	if len(batch.Entries) != 1 || !isUpdatedOnlyAt(batch.Entries[0].Events, at(3)) {
		t.Errorf("entries = %+v, want one entry with only an EventUpdated at updatedAt", batch.Entries)
	}
}

func TestTrackerApply_SortsUpdateWithoutNewEventsByUpdatedAt(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	// #1 was updated at 12:04 without events, and #2 got a comment at 12:02
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{
		pr(2, 2, comment("c2", "bob", 2)),
		pr(1, 4, comment("c1", "alice", -10)),
	})
	if len(batch.Entries) != 2 || batch.Entries[0].Item.Number != 1 || batch.Entries[1].Item.Number != 2 {
		t.Errorf("entries = %+v, want #1 (updated at 12:04) then #2", batch.Entries)
	}
}

func TestTrackerApply_NewItemShowsEventsWithinSearchWindow(t *testing.T) {
	tr := NewTracker(at(-60))
	batch := tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, comment("old", "alice", -90), comment("new", "bob", -5))})
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "new" {
		t.Errorf("event IDs = %v, want only the event after since", got)
	}
}

func TestTrackerApply_RemembersEventsNotShownOnFirstSight(t *testing.T) {
	tr := NewTracker(at(-60))
	// The commit pushed 2 hours ago is outside the search range in which the item was first seen
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, commit("abc", -120), comment("c1", "alice", -5))})

	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, commit("abc", -120), comment("c1", "alice", -5), comment("c2", "bob", 3))})
	if got := eventIDs(batch.Entries[0].Events); len(got) != 1 || got[0] != "c2" {
		t.Errorf("event IDs = %v, want only c2 (abc was fetched before, outside the range)", got)
	}
}

func TestTrackerApply_IgnoresOldEventShiftedIntoFetchedRange(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -5, comment("c1", "alice", -5))})

	// A newer event disappeared, and a comment from before the start in which the item was first
	// seen entered the latest events that are fetched
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{pr(1, 3, comment("older", "carol", -90), comment("c1", "alice", -5))})
	if len(batch.Entries) != 1 || !isUpdatedOnlyAt(batch.Entries[0].Events, at(3)) {
		t.Errorf("entries = %+v, want one entry with only an EventUpdated (the old comment is not new)", batch.Entries)
	}
}

func TestTrackerApply_SortsEntriesByNewestShownEvent(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -30, comment("c1", "alice", -30))})

	// #1 has the newer updatedAt, but its events to show are older than #2's
	batch := tr.Apply(tr.StartPoll(at(5)), []github.Item{
		pr(1, 4, comment("c1", "alice", -30), commit("abc", -20)),
		pr(2, 2, comment("c2", "bob", 2)),
	})
	if len(batch.Entries) != 2 || batch.Entries[0].Item.Number != 2 || batch.Entries[1].Item.Number != 1 {
		t.Errorf("entries = %+v, want #2 then #1", batch.Entries)
	}
}

func TestTrackerApply_ForgetsItemsFarBeforeSearchRange(t *testing.T) {
	tr := NewTracker(at(-60))
	tr.Apply(tr.StartPoll(at(0)), []github.Item{pr(1, -10, comment("c1", "alice", -10))})

	tr.Apply(tr.StartPoll(at(60)), nil)
	// The start is 12:50. The updatedAt of 11:50 is before the start but within seenRetention,
	// so the record is kept
	tr.Apply(tr.StartPoll(at(100)), nil)
	if tr.seen["o/r#1"] == nil {
		t.Fatal("o/r#1 was forgotten within seenRetention")
	}

	// The start is 13:30
	tr.Apply(tr.StartPoll(at(200)), nil)
	if tr.seen["o/r#1"] != nil {
		t.Error("o/r#1 is still remembered after falling seenRetention behind the search range")
	}
}
