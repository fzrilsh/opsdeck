package github

import (
	"testing"

	"opsdeck/internal/domain"
)

func TestDiffEvents(t *testing.T) {
	base := domain.GitHubSummary{
		Account:   "fzrilsh",
		Reachable: true,
		OpenPrs: []domain.GitHubPrItem{
			{
				Number:    55,
				Title:     "feat(backend): add idempotent admin top up endpoint",
				Repo:      "fzrilsh/dompet-digital-kampus",
				Author:    "Ufaii01",
				URL:       "https://github.com/fzrilsh/dompet-digital-kampus/pull/55",
				UpdatedAt: "2026-12-13T04:55:42Z",
				Kind:      "repo_open",
			},
		},
	}

	// 1. Version mismatch silently re-seeds
	s1, ev1, changed1 := DiffEvents(WatchState{Version: 1, Seeded: true, Seen: map[string]string{"pr:old#1": "2026-01-01T00:00:00Z"}}, base)
	if !changed1 || len(ev1) != 0 || s1.Version != StateVersion || !s1.Seeded {
		t.Fatalf("expected silent v2 re-seed, got len=%d version=%d", len(ev1), s1.Version)
	}

	// 2. Unchanged produces 0 events
	s2, ev2, _ := DiffEvents(s1, base)
	if len(ev2) != 0 {
		t.Fatalf("expected 0 events for unchanged PR, got %d", len(ev2))
	}

	// 3. New PR by teammate triggers GitHub New PR
	withNew := base
	withNew.OpenPrs = append(withNew.OpenPrs, domain.GitHubPrItem{
		Number:    2,
		Title:     "docs: add API schema",
		Repo:      "fzrilsh/dompet-digital-kampus-docs",
		Author:    "thanthun",
		URL:       "https://github.com/fzrilsh/dompet-digital-kampus-docs/pull/2",
		UpdatedAt: "2026-12-13T06:10:00Z",
		Kind:      "repo_open",
	})
	s3, ev3, _ := DiffEvents(s2, withNew)
	if len(ev3) != 1 || ev3[0].Title != "GitHub New PR: fzrilsh/dompet-digital-kampus-docs #2" || ev3[0].Body != "@thanthun: docs: add API schema" {
		t.Fatalf("unexpected new PR event: %+v", ev3)
	}

	// 4. Updated PR triggers GitHub PR Updated
	updated := withNew
	updated.OpenPrs = []domain.GitHubPrItem{withNew.OpenPrs[0], withNew.OpenPrs[1]}
	updated.OpenPrs[0].UpdatedAt = "2026-12-13T06:12:00Z"
	s4, ev4, _ := DiffEvents(s3, updated)
	if len(ev4) != 1 || ev4[0].Title != "GitHub PR Updated: fzrilsh/dompet-digital-kampus #55" {
		t.Fatalf("unexpected updated PR event: %+v", ev4)
	}

	// 5. Review requested triggers GitHub Review Requested
	rev := updated
	rev.OpenPrs = []domain.GitHubPrItem{updated.OpenPrs[0], updated.OpenPrs[1]}
	rev.OpenPrs[0].Kind = "review_requested"
	rev.OpenPrs[0].UpdatedAt = "2026-12-13T06:15:00Z"
	s5, ev5, _ := DiffEvents(s4, rev)
	if len(ev5) != 1 || ev5[0].Title != "GitHub Review Requested: fzrilsh/dompet-digital-kampus #55" {
		t.Fatalf("unexpected review PR event: %+v", ev5)
	}

	// 6. PR removed from OpenPrs emits KindPRVanished so monitor can report Merged/Closed
	closed := rev
	closed.OpenPrs = []domain.GitHubPrItem{rev.OpenPrs[1]}
	_, detailed6, _ := DiffEventsDetailed(s5, closed)
	if len(detailed6) != 1 || detailed6[0].Kind != KindPRVanished || detailed6[0].Number != 55 {
		t.Fatalf("expected KindPRVanished for #55, got %+v", detailed6)
	}

	// 7. Upgrade from old state with nil OpenPrs initializes OpenPrs silently without vanished-PR spam
	oldState := WatchState{
		Version: StateVersion,
		Seeded:  true,
		Seen: map[string]string{
			"pr:fzrilsh/dompet-digital-kampus#99": "2026-12-12T00:00:00Z",
			"pr:fzrilsh/dompet-digital-kampus#55": "2026-12-13T04:55:42Z",
		},
		OpenPrs: nil,
	}
	s7, detailed7, _ := DiffEventsDetailed(oldState, base)
	if len(detailed7) != 0 || len(s7.OpenPrs) != 1 {
		t.Fatalf("expected silent OpenPrs initialization, got events=%+v openPrs=%v", detailed7, s7.OpenPrs)
	}
}
