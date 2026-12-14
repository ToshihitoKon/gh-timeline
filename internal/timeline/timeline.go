// Package timeline compares search results against what has already been shown and extracts
// only the new updates.
package timeline

import (
	"slices"
	"time"

	"github.com/ToshihitoKon/gh-timeline/internal/github"
)

// searchLagOverlap is how far back before the previous poll's start time the search reaches.
//
// GitHub's search index can reflect an update several minutes late, so searching from exactly
// the previous start time misses PRs / issues updated in between. Duplicates fetched this way are
// discarded by Tracker by comparing them with the IDs of already shown events, so a wider window
// never causes double display.
const searchLagOverlap = 10 * time.Minute

// seenRetention is how far before the search range's start a PR / issue may have been updated
// and still keep its record of already shown content.
//
// Records are not dropped exactly at the start because the search's updated: filters by the time
// in the search index, which is not guaranteed to match updatedAt in the response. If a PR /
// issue dropped just before the start comes back in a search, it is treated as never seen, and
// already shown events since that poll's start are shown again.
// One hour was chosen as a window well larger than searchLagOverlap. The number of records kept
// stays around a few polls' worth of search results.
const seenRetention = time.Hour

// Entry is the update to one PR / issue found in one poll.
type Entry struct {
	// Item is the item with Events emptied. Entry stays around as history, so it does not keep
	// fetched events that are not shown.
	Item github.Item
	// Events are the events not shown yet (oldest first, at least one).
	// When the item was updated only by operations that are not fetched, such as editing the
	// title or body or changing labels, this is a single EventUpdated at the updatedAt time.
	Events []github.Event
}

// shownAt is the time Entry is sorted by. Events are oldest first, so the last event is the
// newest.
func (e Entry) shownAt() time.Time {
	return e.Events[len(e.Events)-1].At
}

// Batch is the set of updates found in one poll.
type Batch struct {
	CheckedAt time.Time
	Entries   []Entry // newest first by the events shown
}

// Tracker remembers already shown updates and puts only new updates into a Batch.
type Tracker struct {
	// firstSince is the start of the range searched on the first poll. Later polls never search
	// before it either.
	firstSince time.Time
	// seen is the already shown content per PR / issue Key.
	seen map[string]*seenItem
	// lastStartedAt is the start time of the most recent successful poll.
	// A failed poll does not advance it, so the next search range also covers the failed one.
	lastStartedAt time.Time
}

// seenItem is the already shown content of one PR / issue.
type seenItem struct {
	// firstSince is the start of the search range of the poll that first saw the item.
	firstSince time.Time
	// updatedAt is the largest updatedAt seen so far.
	// It is used only to detect updates without events (such as a title edit).
	updatedAt time.Time
	// eventIDs are the IDs of fetched events, including ones before the search range's start
	// that were not shown, so that the next poll does not show them as new.
	// Commits not shown because their push time was unknown are not included, so that they can
	// be shown when a later poll gets the push time and finds they were pushed after the start.
	eventIDs map[string]bool
}

// NewTracker creates a Tracker. firstSince is the start of the range searched on the first poll.
//
// The first start is not decided when the first poll starts, because then each time the first
// poll fails and is retried the start would shift later, missing updates made while it was
// failing.
func NewTracker(firstSince time.Time) *Tracker {
	return &Tracker{firstSince: firstSince.Truncate(time.Second), seen: map[string]*seenItem{}}
}

// FirstSince returns the start of the range searched on the first poll.
func (t *Tracker) FirstSince() time.Time {
	return t.firstSince
}

// Since returns the start of the range searched on the next poll.
//
// The search passes a time in whole seconds to updated:>=, so the start compared with event
// times is also truncated to seconds to match the search.
func (t *Tracker) Since() time.Time {
	since := t.lastStartedAt.Add(-searchLagOverlap).Truncate(time.Second)
	// When no poll has succeeded yet and lastStartedAt is zero, this also yields the first start.
	// Without clamping up here when -since is shorter than searchLagOverlap, updates from before
	// the first start would be shown as new.
	if since.Before(t.firstSince) {
		return t.firstSince
	}
	return since
}

// Apply extracts the new updates from the search results of poll p.
func (t *Tracker) Apply(p Poll, items []github.Item) Batch {
	batch := Batch{CheckedAt: p.StartedAt}
	for _, item := range items {
		if entry, ok := t.newEntry(item, p.Since); ok {
			batch.Entries = append(batch.Entries, entry)
		}
	}
	slices.SortStableFunc(batch.Entries, func(a, b Entry) int { return b.shownAt().Compare(a.shownAt()) })
	t.forgetBefore(p.Since.Add(-seenRetention))
	t.lastStartedAt = p.StartedAt
	return batch
}

// newEntry turns the not yet shown updates of item into an Entry and remembers them as already
// shown. It returns ok=false if there is no update to show.
func (t *Tracker) newEntry(item github.Item, since time.Time) (entry Entry, ok bool) {
	key := item.Key()
	s, isSeen := t.seen[key]
	if !isSeen {
		s = &seenItem{firstSince: since, eventIDs: map[string]bool{}}
		t.seen[key] = s
	}
	isUpdated := !isSeen || item.UpdatedAt.After(s.updatedAt)

	var events []github.Event
	for _, ev := range item.Events {
		isNew := isNewEvent(ev, s)
		if isNew {
			events = append(events, ev)
		}
		if isNew || !ev.IsPushTimeUnknown {
			s.eventIDs[ev.ID] = true
		}
	}
	if isUpdated {
		s.updatedAt = item.UpdatedAt
	}

	if len(events) == 0 {
		if !isUpdated {
			return Entry{}, false
		}
		events = []github.Event{{Type: github.EventUpdated, At: item.UpdatedAt}}
	}
	item.Events = nil
	return Entry{Item: item, Events: events}, true
}

// isNewEvent reports whether ev should be shown as new.
//
// It shows events whose ID has not been seen yet and that are at or after the start of the
// search range in which the item was first seen. Already shown PRs / issues are also filtered by
// that start because only the latest 10 events are fetched, so for each deleted comment or each
// commit removed by a force push, an older event enters the fetched range.
func isNewEvent(ev github.Event, s *seenItem) bool {
	if s.eventIDs[ev.ID] {
		return false
	}
	// Not compared with After, because the search's updated:>= also returns PRs / issues updated
	// exactly at the start. With After, that PR / issue's events would be dropped and only
	// "updated -" would be shown.
	return !ev.At.Before(s.firstSince)
}

// forgetBefore discards the records of PRs / issues whose updatedAt is before threshold.
func (t *Tracker) forgetBefore(threshold time.Time) {
	for key, s := range t.seen {
		if s.updatedAt.Before(threshold) {
			delete(t.seen, key)
		}
	}
}
