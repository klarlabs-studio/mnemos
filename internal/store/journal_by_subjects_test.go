package store_test

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
)

// Every backend reads the journal entries of the given kinds for many
// subjects in one query. Retraction depends on it to avoid a round trip per
// episode (ADR 0043); a backend without it falls back to that, so its absence
// is a failure here, not a skip.
func TestJournal_ListBySubjectsAcrossBackends(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for _, b := range openBackends(t) {
		lister, ok := b.conn.Journal.(ports.JournalSubjectsLister)
		if !ok {
			t.Errorf("%s: journal does not implement ports.JournalSubjectsLister", b.name)
			continue
		}
		entries := []domain.JournalEntry{
			{ID: "jb-1", At: at, Kind: "event_retraction", SubjectID: "ev-1", Data: "{}"},
			{ID: "jb-2", At: at.Add(time.Minute), Kind: "event_unretraction", SubjectID: "ev-1", Data: "{}"},
			{ID: "jb-3", At: at, Kind: "event_retraction", SubjectID: "ev-2", Data: "{}"},
			{ID: "jb-4", At: at, Kind: "trust_change", SubjectID: "ev-1", Data: "{}"},
			{ID: "jb-5", At: at, Kind: "event_retraction", SubjectID: "ev-3", Data: "{}"},
		}
		if err := b.conn.Journal.Append(ctx, entries); err != nil {
			t.Fatalf("%s: append: %v", b.name, err)
		}
		got, err := lister.ListBySubjects(ctx, []string{"ev-1", "ev-2", "ev-none"}, []string{"event_retraction", "event_unretraction"})
		if err != nil {
			t.Fatalf("%s: ListBySubjects: %v", b.name, err)
		}
		ids := make([]string, len(got))
		for i, e := range got {
			ids[i] = e.ID
		}
		sort.Strings(ids)
		if strings.Join(ids, " ") != "jb-1 jb-2 jb-3" {
			t.Errorf("%s: ListBySubjects = %v, want [jb-1 jb-2 jb-3]", b.name, ids)
		}
		if empty, err := lister.ListBySubjects(ctx, nil, []string{"event_retraction"}); err != nil || len(empty) != 0 {
			t.Errorf("%s: no subjects = %v, %v; want empty", b.name, empty, err)
		}
	}
}

// Every backend pages through the entries of one kind, newest first, so a
// reader can see all of them however many there are (#617 e).
func TestJournal_ListKindPageAcrossBackends(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	for _, b := range openBackends(t) {
		pager, ok := b.conn.Journal.(ports.JournalKindPager)
		if !ok {
			t.Errorf("%s: journal does not implement ports.JournalKindPager", b.name)
			continue
		}
		var entries []domain.JournalEntry
		for i := 0; i < 5; i++ {
			entries = append(entries, domain.JournalEntry{ID: "jp-" + string(rune('a'+i)), At: at.Add(time.Duration(i) * time.Minute),
				Kind: "page_kind", SubjectID: "s", Data: "{}"})
		}
		entries = append(entries, domain.JournalEntry{ID: "jp-other", At: at, Kind: "other_kind", SubjectID: "s", Data: "{}"})
		if err := b.conn.Journal.Append(ctx, entries); err != nil {
			t.Fatalf("%s: append: %v", b.name, err)
		}
		var ids []string
		for offset := 0; ; offset += 2 {
			page, err := pager.ListKindPage(ctx, "page_kind", offset, 2)
			if err != nil {
				t.Fatalf("%s: page: %v", b.name, err)
			}
			if len(page) == 0 {
				break
			}
			for _, e := range page {
				ids = append(ids, e.ID)
			}
		}
		if strings.Join(ids, " ") != "jp-e jp-d jp-c jp-b jp-a" {
			t.Errorf("%s: pages = %v, want jp-e … jp-a newest first", b.name, ids)
		}
	}
}
