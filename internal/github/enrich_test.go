package github

import (
	"strings"
	"testing"
)

func TestCleanSnippet(t *testing.T) {
	raw := "<!-- ccr-overview-v2 -->\n### Changes recommended\nPlease check **auth** in [`handler.go`](https://example.com) and `token`."
	got := cleanSnippet(raw, 120)
	if strings.Contains(got, "<!--") || strings.Contains(got, "###") || strings.Contains(got, "**") || strings.Contains(got, "https://") {
		t.Fatalf("markdown/comment artifacts leaked into snippet: %q", got)
	}
	want := "Changes recommended Please check auth in handler.go and token."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	truncated := cleanSnippet(strings.Repeat("word ", 40), 30)
	if len(truncated) > 30 || !strings.HasSuffix(truncated, "...") {
		t.Fatalf("expected <=30 chars ending with ..., got %q (len=%d)", truncated, len(truncated))
	}
}

func TestFormatNewPRAndClosedOrMerged(t *testing.T) {
	detail := &PRDetail{
		Number:    59,
		Title:     "feat(topup): add webhook handler",
		Draft:     false,
		Commits:   2,
		Additions: 120,
		Deletions: 5,
		User:      &struct{ Login string `json:"login"` }{Login: "Ufaii01"},
		Head:      struct{ Ref string `json:"ref"` }{Ref: "feat/BE-04"},
		Base:      struct{ Ref string `json:"ref"` }{Ref: "main"},
	}

	newP := FormatNewPRPayload("fzrilsh/dompet-digital-kampus", 59, "", "", detail)
	if newP.Title != "New PR · dompet-digital-kampus #59" {
		t.Fatalf("unexpected title: %q", newP.Title)
	}
	if !strings.Contains(newP.Body, "@Ufaii01 opened") || !strings.Contains(newP.Body, "feat/BE-04 -> main, 2 commits, +120/-5") {
		t.Fatalf("unexpected body: %q", newP.Body)
	}

	mergedDetail := &PRDetail{
		Number:   55,
		Title:    "feat(backend): add idempotent admin top up endpoint",
		State:    "closed",
		Merged:   true,
		MergedBy: &struct{ Login string `json:"login"` }{Login: "fzrilsh"},
		Base:     struct{ Ref string `json:"ref"` }{Ref: "main"},
	}
	mp, ok := FormatClosedOrMergedPayload("fzrilsh/dompet-digital-kampus", 55, "", "", mergedDetail)
	if !ok || mp.Title != "PR Merged · dompet-digital-kampus #55" || !strings.Contains(mp.Body, "@fzrilsh merged") {
		t.Fatalf("unexpected merged payload (ok=%v): %+v", ok, mp)
	}

	closedDetail := &PRDetail{
		Number: 54,
		Title:  "experiment: unused route",
		State:  "closed",
		Merged: false,
		User:   &struct{ Login string `json:"login"` }{Login: "Ufaii01"},
	}
	cp, ok := FormatClosedOrMergedPayload("fzrilsh/dompet-digital-kampus", 54, "", "", closedDetail)
	if !ok || cp.Title != "PR Closed · dompet-digital-kampus #54" || !strings.Contains(cp.Body, "@Ufaii01 was closed") {
		t.Fatalf("unexpected closed payload (ok=%v): %+v", ok, cp)
	}
}

func TestFormatTimelineActivityAllEvents(t *testing.T) {
	repo := "fzrilsh/dompet-digital-kampus"
	title := "feat(backend): add idempotent admin top up endpoint"
	since := "2026-12-13T04:00:00Z"

	// 1. Single commit
	p := FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{
			Event:   "committed",
			SHA:     "a009c2012345",
			Message: "feat(topup): handle duplicate keys\n\nextended description",
			Author:  &TimelineActor{Name: "Ufaii01", Date: "2026-12-13T04:10:00Z"},
		},
	}, nil)
	if p.Title != "New Commit · dompet-digital-kampus #55" || !strings.Contains(p.Body, "@Ufaii01 pushed a009c20 on #55") {
		t.Fatalf("single commit mismatch: %+v", p)
	}

	// 2. Multiple commits
	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{Event: "committed", SHA: "1111111", Message: "first", Author: &TimelineActor{Name: "Ufaii01", Date: "2026-12-13T04:05:00Z"}},
		{Event: "committed", SHA: "2222222", Message: "fix edge case", Author: &TimelineActor{Name: "Ufaii01", Date: "2026-12-13T04:10:00Z"}},
	}, nil)
	if p.Title != "2 New Commits · dompet-digital-kampus #55" || !strings.Contains(p.Body, "pushed 2 commits to #55 (latest 2222222: \"fix edge case\")") {
		t.Fatalf("multi commit mismatch: %+v", p)
	}

	// 3. Review states: approved & changes_requested
	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{
			Event:       "reviewed",
			State:       "changes_requested",
			Body:        "Please validate negative amounts first",
			User:        &TimelineActor{Login: "fzrilsh"},
			SubmittedAt: "2026-12-13T04:15:00Z",
		},
	}, nil)
	if p.Title != "Changes Requested · dompet-digital-kampus #55" || !strings.Contains(p.Body, "@fzrilsh requested changes on #55: \"Please validate negative amounts first\"") {
		t.Fatalf("changes_requested mismatch: %+v", p)
	}

	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{
			Event:       "reviewed",
			State:       "approved",
			Body:        "LGTM, ship it!",
			User:        &TimelineActor{Login: "fzrilsh"},
			SubmittedAt: "2026-12-13T04:16:00Z",
		},
	}, nil)
	if p.Title != "PR Approved · dompet-digital-kampus #55" || !strings.Contains(p.Body, "@fzrilsh approved #55: \"LGTM, ship it!\"") {
		t.Fatalf("approved mismatch: %+v", p)
	}

	// 4. General comment vs newer inline diff comment
	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{
			Event:     "commented",
			Body:      "older issue comment",
			Actor:     &TimelineActor{Login: "Ufaii01"},
			CreatedAt: "2026-12-13T04:10:00Z",
		},
	}, []InlinePRComment{
		{
			Body:      "Nit: extract SQL query into repository helper",
			Path:      "internal/topup/handler.go",
			UpdatedAt: "2026-12-13T04:20:00Z",
			User:      &struct{ Login string `json:"login"` }{Login: "fzrilsh"},
		},
	})
	if p.Title != "PR Comment · dompet-digital-kampus #55" || !strings.Contains(p.Body, "@fzrilsh on #55 (handler.go)") {
		t.Fatalf("inline comment mismatch: %+v", p)
	}

	// 5. Skips low-signal cross-referenced when real event exists
	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{
			Event:     "renamed",
			Actor:     &TimelineActor{Login: "Ufaii01"},
			CreatedAt: "2026-12-13T04:22:00Z",
			Rename:    &struct{ From string `json:"from"`; To string `json:"to"` }{From: "old", To: "feat(backend): topup v2"},
		},
		{
			Event:     "cross-referenced",
			Actor:     &TimelineActor{Login: "fzrilsh"},
			CreatedAt: "2026-12-13T04:25:00Z",
		},
	}, nil)
	if p.Title != "PR Renamed · dompet-digital-kampus #55" || !strings.Contains(p.Body, "feat(backend): topup v2") {
		t.Fatalf("renamed / skip low signal mismatch: %+v", p)
	}

	// 6. Ready for review & labeled & force-push
	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{Event: "ready_for_review", Actor: &TimelineActor{Login: "Ufaii01"}, CreatedAt: "2026-12-13T04:25:00Z"},
	}, nil)
	if p.Title != "PR Ready · dompet-digital-kampus #55" {
		t.Fatalf("ready_for_review mismatch: %+v", p)
	}

	p = FormatTimelineActivity(repo, 55, title, "Ufaii01", since, "", []TimelineEvent{
		{Event: "head_ref_force_pushed", Actor: &TimelineActor{Login: "Ufaii01"}, CreatedAt: "2026-12-13T04:25:00Z"},
	}, nil)
	if p.Title != "Force Push · dompet-digital-kampus #55" {
		t.Fatalf("force push mismatch: %+v", p)
	}
}
