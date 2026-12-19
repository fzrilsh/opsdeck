package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/push"
)

var (
	htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	codeFenceRe   = regexp.MustCompile("(?s)```[a-zA-Z0-9_-]*\\n?(.*?)```")
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHeadingRe   = regexp.MustCompile(`(?m)^#{1,6}\s*`)
	mdBulletRe    = regexp.MustCompile(`(?m)^\s*[-*+]\s+`)
	whitespaceRe  = regexp.MustCompile(`\s+`)
	linkLastRe    = regexp.MustCompile(`<https://api\.github\.com([^>]+)>;\s*rel="last"`)
)

func shortRepoName(fullRepo string) string {
	if idx := strings.LastIndexByte(fullRepo, '/'); idx != -1 && idx+1 < len(fullRepo) {
		return fullRepo[idx+1:]
	}
	return fullRepo
}

func cleanSnippet(raw string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 140
	}
	s := htmlCommentRe.ReplaceAllString(raw, " ")
	s = codeFenceRe.ReplaceAllString(s, " $1 ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdHeadingRe.ReplaceAllString(s, "")
	s = mdBulletRe.ReplaceAllString(s, "")
	s = strings.NewReplacer("**", "", "__", "", "`", "", "*", "", "###", "", "##", "").Replace(s)
	s = whitespaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > maxLen {
		if maxLen > 3 {
			return strings.TrimSpace(string(runes[:maxLen-3])) + "..."
		}
		return string(runes[:maxLen])
	}
	return s
}

func firstLine(raw string, maxLen int) string {
	line := strings.SplitN(strings.TrimSpace(raw), "\n", 2)[0]
	return cleanSnippet(line, maxLen)
}

type PRDetail struct {
	Number       int    `json:"number"`
	Title        string `json:"title"`
	State        string `json:"state"`
	Draft        bool   `json:"draft"`
	Merged       bool   `json:"merged"`
	Commits      int    `json:"commits"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	ChangedFiles int    `json:"changed_files"`
	Body         string `json:"body"`
	User         *struct {
		Login string `json:"login"`
	} `json:"user"`
	MergedBy *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type TimelineActor struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	Date  string `json:"date"`
}

type TimelineEvent struct {
	Event       string         `json:"event"`
	Actor       *TimelineActor `json:"actor"`
	User        *TimelineActor `json:"user"`
	Author      *TimelineActor `json:"author"`
	Committer   *TimelineActor `json:"committer"`
	State       string         `json:"state"`
	SHA         string         `json:"sha"`
	Message     string         `json:"message"`
	Body        string         `json:"body"`
	CreatedAt   string         `json:"created_at"`
	SubmittedAt string         `json:"submitted_at"`
	Label       *struct {
		Name string `json:"name"`
	} `json:"label"`
	RequestedReviewer *struct {
		Login string `json:"login"`
	} `json:"requested_reviewer"`
	Rename *struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"rename"`
}

type InlinePRComment struct {
	Body      string `json:"body"`
	Path      string `json:"path"`
	UpdatedAt string `json:"updated_at"`
	CreatedAt string `json:"created_at"`
	User      *struct {
		Login string `json:"login"`
	} `json:"user"`
}

type IssueComment struct {
	Body      string `json:"body"`
	UpdatedAt string `json:"updated_at"`
	CreatedAt string `json:"created_at"`
	User      *struct {
		Login string `json:"login"`
	} `json:"user"`
}

func timelineEventTimeMs(ev TimelineEvent) int64 {
	for _, raw := range []string{ev.CreatedAt, ev.SubmittedAt} {
		if ts := parseTimeUnix(raw); ts > 0 {
			return ts
		}
	}
	if ev.Author != nil {
		if ts := parseTimeUnix(ev.Author.Date); ts > 0 {
			return ts
		}
	}
	if ev.Committer != nil {
		if ts := parseTimeUnix(ev.Committer.Date); ts > 0 {
			return ts
		}
	}
	return 0
}

func timelineActorName(ev TimelineEvent, fallback string) string {
	for _, a := range []*TimelineActor{ev.Actor, ev.User, ev.Author, ev.Committer} {
		if a != nil {
			if strings.TrimSpace(a.Login) != "" {
				return strings.TrimSpace(a.Login)
			}
			if strings.TrimSpace(a.Name) != "" {
				return strings.TrimSpace(a.Name)
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	return "someone"
}

func isLowSignalEvent(name string) bool {
	switch name {
	case "copilot_work_started", "subscribed", "unsubscribed", "mentioned", "cross-referenced", "referenced":
		return true
	default:
		return false
	}
}

func FormatNewPRPayload(repo string, prNumber int, prTitle, author string, detail *PRDetail) push.Payload {
	shortRepo := shortRepoName(repo)
	cleanTitle := strings.TrimSpace(prTitle)
	if detail != nil && strings.TrimSpace(detail.Title) != "" {
		cleanTitle = strings.TrimSpace(detail.Title)
	}
	if author == "" && detail != nil && detail.User != nil && detail.User.Login != "" {
		author = detail.User.Login
	}
	if author == "" {
		author = "someone"
	}

	titlePrefix := "New PR"
	if detail != nil && detail.Draft {
		titlePrefix = "New Draft PR"
	}
	title := fmt.Sprintf("%s · %s #%d", titlePrefix, shortRepo, prNumber)

	var body string
	if detail != nil && detail.Head.Ref != "" && detail.Base.Ref != "" {
		body = fmt.Sprintf("@%s opened %q (%s -> %s, %d commits, +%d/-%d)",
			author, cleanSnippet(cleanTitle, 80), detail.Head.Ref, detail.Base.Ref, detail.Commits, detail.Additions, detail.Deletions)
	} else {
		body = fmt.Sprintf("@%s opened %q", author, cleanSnippet(cleanTitle, 110))
	}

	return push.Payload{
		Title: title,
		Body:  body,
		Tag:   fmt.Sprintf("gh-pr:%s#%d", repo, prNumber),
		URL:   "/?tab=github",
	}
}

func FormatClosedOrMergedPayload(repo string, prNumber int, fallbackTitle, fallbackAuthor string, detail *PRDetail) (push.Payload, bool) {
	shortRepo := shortRepoName(repo)
	titleText := strings.TrimSpace(fallbackTitle)
	author := fallbackAuthor
	if detail != nil {
		if strings.TrimSpace(detail.Title) != "" {
			titleText = strings.TrimSpace(detail.Title)
		}
		if detail.User != nil && detail.User.Login != "" {
			author = detail.User.Login
		}
	}
	if detail == nil || detail.State == "open" {
		return push.Payload{}, false
	}

	if detail.Merged {
		mergedBy := author
		if detail.MergedBy != nil && detail.MergedBy.Login != "" {
			mergedBy = detail.MergedBy.Login
		}
		if mergedBy == "" {
			mergedBy = "someone"
		}
		base := detail.Base.Ref
		if base == "" {
			base = "main"
		}
		return push.Payload{
			Title: fmt.Sprintf("PR Merged · %s #%d", shortRepo, prNumber),
			Body:  fmt.Sprintf("@%s merged %q into %s", mergedBy, cleanSnippet(titleText, 90), base),
			Tag:   fmt.Sprintf("gh-pr:%s#%d", repo, prNumber),
			URL:   "/?tab=github",
		}, true
	}

	if author != "" {
		return push.Payload{
			Title: fmt.Sprintf("PR Closed · %s #%d", shortRepo, prNumber),
			Body:  fmt.Sprintf("PR #%d %q by @%s was closed without merge", prNumber, cleanSnippet(titleText, 90), author),
			Tag:   fmt.Sprintf("gh-pr:%s#%d", repo, prNumber),
			URL:   "/?tab=github",
		}, true
	}

	return push.Payload{
		Title: fmt.Sprintf("PR Closed · %s #%d", shortRepo, prNumber),
		Body:  fmt.Sprintf("PR #%d %q was closed without merge", prNumber, cleanSnippet(titleText, 90)),
		Tag:   fmt.Sprintf("gh-pr:%s#%d", repo, prNumber),
		URL:   "/?tab=github",
	}, true
}

func FormatTimelineActivity(
	repo string,
	prNumber int,
	prTitle string,
	prAuthor string,
	sinceISO string,
	reasonOverride string,
	timeline []TimelineEvent,
	inlineComments []InlinePRComment,
) push.Payload {
	shortRepo := shortRepoName(repo)
	tag := fmt.Sprintf("gh-pr:%s#%d", repo, prNumber)
	cleanTitle := cleanSnippet(prTitle, 80)

	cutoffMs := int64(0)
	if sinceISO != "" {
		if ts := parseTimeUnix(sinceISO); ts > 0 {
			cutoffMs = ts - 5000
		}
	}

	var recent []TimelineEvent
	for _, ev := range timeline {
		ts := timelineEventTimeMs(ev)
		if cutoffMs == 0 || ts >= cutoffMs {
			recent = append(recent, ev)
		}
	}
	if len(recent) == 0 && len(timeline) > 0 {
		recent = timeline
	}

	var latestInline *InlinePRComment
	var latestInlineTs int64
	for i := range inlineComments {
		c := &inlineComments[i]
		ts := parseTimeUnix(c.UpdatedAt)
		if ts == 0 {
			ts = parseTimeUnix(c.CreatedAt)
		}
		if (cutoffMs == 0 || ts >= cutoffMs) && ts >= latestInlineTs {
			latestInlineTs = ts
			latestInline = c
		}
	}

	// Pick the latest meaningful timeline event, ignoring low-signal events if any high-signal event exists.
	var chosen *TimelineEvent
	var chosenTs int64
	var newCommits []TimelineEvent
	for i := range recent {
		ev := &recent[i]
		if ev.Event == "committed" {
			newCommits = append(newCommits, *ev)
		}
		if isLowSignalEvent(ev.Event) {
			continue
		}
		ts := timelineEventTimeMs(*ev)
		if chosen == nil || ts >= chosenTs {
			chosen = ev
			chosenTs = ts
		}
	}

	// If an inline review comment is newer than the chosen timeline event (or timeline had nothing), prefer inline comment.
	if latestInline != nil && (chosen == nil || latestInlineTs > chosenTs) {
		actor := "someone"
		if latestInline.User != nil && latestInline.User.Login != "" {
			actor = latestInline.User.Login
		}
		snippet := cleanSnippet(latestInline.Body, 110)
		where := fmt.Sprintf("#%d", prNumber)
		if latestInline.Path != "" {
			where = fmt.Sprintf("#%d (%s)", prNumber, shortRepoName(latestInline.Path))
		}
		body := fmt.Sprintf("@%s on %s: %q", actor, where, snippet)
		if snippet == "" {
			body = fmt.Sprintf("@%s added an inline review comment on %s", actor, where)
		}
		return push.Payload{
			Title: fmt.Sprintf("PR Comment · %s #%d", shortRepo, prNumber),
			Body:  body,
			Tag:   tag,
			URL:   "/?tab=github",
		}
	}

	if chosen != nil {
		actor := timelineActorName(*chosen, prAuthor)
		switch chosen.Event {
		case "committed":
			lastCommit := newCommits[len(newCommits)-1]
			cActor := timelineActorName(lastCommit, prAuthor)
			sha := lastCommit.SHA
			if len(sha) > 7 {
				sha = sha[:7]
			}
			msg := firstLine(lastCommit.Message, 90)
			if len(newCommits) <= 1 {
				body := fmt.Sprintf("@%s pushed %s on #%d: %q", cActor, sha, prNumber, msg)
				if sha == "" {
					body = fmt.Sprintf("@%s pushed a new commit on #%d: %q", cActor, prNumber, msg)
				}
				return push.Payload{
					Title: fmt.Sprintf("New Commit · %s #%d", shortRepo, prNumber),
					Body:  body,
					Tag:   tag,
					URL:   "/?tab=github",
				}
			}
			return push.Payload{
				Title: fmt.Sprintf("%d New Commits · %s #%d", len(newCommits), shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s pushed %d commits to #%d (latest %s: %q)", cActor, len(newCommits), prNumber, sha, msg),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "head_ref_force_pushed":
			return push.Payload{
				Title: fmt.Sprintf("Force Push · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s force-pushed branch on %q", actor, cleanTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "reviewed":
			snippet := cleanSnippet(chosen.Body, 110)
			switch strings.ToLower(chosen.State) {
			case "approved":
				body := fmt.Sprintf("@%s approved #%d: %q", actor, prNumber, cleanTitle)
				if snippet != "" {
					body = fmt.Sprintf("@%s approved #%d: %q", actor, prNumber, snippet)
				}
				return push.Payload{
					Title: fmt.Sprintf("PR Approved · %s #%d", shortRepo, prNumber),
					Body:  body,
					Tag:   tag,
					URL:   "/?tab=github",
				}
			case "changes_requested":
				body := fmt.Sprintf("@%s requested changes on #%d (%q)", actor, prNumber, cleanTitle)
				if snippet != "" {
					body = fmt.Sprintf("@%s requested changes on #%d: %q", actor, prNumber, snippet)
				}
				return push.Payload{
					Title: fmt.Sprintf("Changes Requested · %s #%d", shortRepo, prNumber),
					Body:  body,
					Tag:   tag,
					URL:   "/?tab=github",
				}
			default:
				body := fmt.Sprintf("@%s reviewed #%d (%q)", actor, prNumber, cleanTitle)
				if snippet != "" {
					body = fmt.Sprintf("@%s reviewed #%d: %q", actor, prNumber, snippet)
				}
				return push.Payload{
					Title: fmt.Sprintf("PR Review · %s #%d", shortRepo, prNumber),
					Body:  body,
					Tag:   tag,
					URL:   "/?tab=github",
				}
			}

		case "commented":
			snippet := cleanSnippet(chosen.Body, 110)
			body := fmt.Sprintf("@%s commented on #%d (%q)", actor, prNumber, cleanTitle)
			if snippet != "" {
				body = fmt.Sprintf("@%s commented on #%d: %q", actor, prNumber, snippet)
			}
			return push.Payload{
				Title: fmt.Sprintf("PR Comment · %s #%d", shortRepo, prNumber),
				Body:  body,
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "review_requested":
			reviewer := "a reviewer"
			if chosen.RequestedReviewer != nil && chosen.RequestedReviewer.Login != "" {
				reviewer = "@" + chosen.RequestedReviewer.Login
			}
			return push.Payload{
				Title: fmt.Sprintf("Review Requested · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s asked %s to review %q", actor, reviewer, cleanTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "renamed":
			newTitle := cleanTitle
			if chosen.Rename != nil && strings.TrimSpace(chosen.Rename.To) != "" {
				newTitle = cleanSnippet(chosen.Rename.To, 100)
			}
			return push.Payload{
				Title: fmt.Sprintf("PR Renamed · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s renamed #%d to %q", actor, prNumber, newTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "ready_for_review":
			return push.Payload{
				Title: fmt.Sprintf("PR Ready · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s marked #%d ready for review: %q", actor, prNumber, cleanTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "convert_to_draft":
			return push.Payload{
				Title: fmt.Sprintf("PR Draft · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s converted #%d to draft: %q", actor, prNumber, cleanTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}

		case "labeled":
			lbl := "a label"
			if chosen.Label != nil && chosen.Label.Name != "" {
				lbl = chosen.Label.Name
			}
			return push.Payload{
				Title: fmt.Sprintf("PR Labeled · %s #%d", shortRepo, prNumber),
				Body:  fmt.Sprintf("@%s added label %q on #%d: %q", actor, lbl, prNumber, cleanTitle),
				Tag:   tag,
				URL:   "/?tab=github",
			}
		}
	}

	if reasonOverride == "review_requested" {
		body := fmt.Sprintf("@%s needs your review on %q", prAuthor, cleanTitle)
		if prAuthor == "" {
			body = fmt.Sprintf("Review requested on %q", cleanTitle)
		}
		return push.Payload{
			Title: fmt.Sprintf("Review Requested · %s #%d", shortRepo, prNumber),
			Body:  body,
			Tag:   tag,
			URL:   "/?tab=github",
		}
	}

	body := fmt.Sprintf("%q has new activity", cleanTitle)
	if prAuthor != "" {
		body = fmt.Sprintf("@%s: %q has new activity", prAuthor, cleanTitle)
	}
	return push.Payload{
		Title: fmt.Sprintf("PR Updated · %s #%d", shortRepo, prNumber),
		Body:  body,
		Tag:   tag,
		URL:   "/?tab=github",
	}
}

func (c *Client) FetchPRDetail(ctx context.Context, repo string, prNumber int) (*PRDetail, error) {
	var detail PRDetail
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, prNumber)
	if err := c.ghFetch(ctx, path, 6*time.Second, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *Client) FetchLatestPRActivity(
	ctx context.Context,
	repo string,
	prNumber int,
	prTitle string,
	prAuthor string,
	sinceISO string,
	reasonOverride string,
) push.Payload {
	if c.token == "" {
		return FormatTimelineActivity(repo, prNumber, prTitle, prAuthor, sinceISO, reasonOverride, nil, nil)
	}

	var (
		timeline       []TimelineEvent
		inlineComments []InlinePRComment
		wg             sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		firstPath := fmt.Sprintf("/repos/%s/issues/%d/timeline?per_page=100", repo, prNumber)
		linkHdr, err := c.ghFetchWithLink(ctx, firstPath, 6*time.Second, &timeline)
		if err != nil {
			return
		}
		if m := linkLastRe.FindStringSubmatch(linkHdr); len(m) == 2 && m[1] != firstPath {
			var lastPage []TimelineEvent
			if lerr := c.ghFetch(ctx, m[1], 6*time.Second, &lastPage); lerr == nil && len(lastPage) > 0 {
				timeline = lastPage
			}
		}
	}()
	go func() {
		defer wg.Done()
		cPath := fmt.Sprintf("/repos/%s/pulls/%d/comments?sort=updated&direction=desc&per_page=3", repo, prNumber)
		_ = c.ghFetch(ctx, cPath, 5*time.Second, &inlineComments)
	}()
	wg.Wait()

	return FormatTimelineActivity(repo, prNumber, prTitle, prAuthor, sinceISO, reasonOverride, timeline, inlineComments)
}

func (c *Client) FetchNewPRNotification(ctx context.Context, repo string, prNumber int, prTitle, prAuthor string) push.Payload {
	if c.token == "" {
		return FormatNewPRPayload(repo, prNumber, prTitle, prAuthor, nil)
	}
	detail, err := c.FetchPRDetail(ctx, repo, prNumber)
	if err != nil {
		return FormatNewPRPayload(repo, prNumber, prTitle, prAuthor, nil)
	}
	return FormatNewPRPayload(repo, prNumber, prTitle, prAuthor, detail)
}

func (c *Client) EnrichPRClosedOrMerged(ctx context.Context, repo string, prNumber int, fallbackTitle, fallbackAuthor string) (push.Payload, bool) {
	if c.token == "" {
		return push.Payload{}, false
	}
	detail, err := c.FetchPRDetail(ctx, repo, prNumber)
	if err != nil {
		return push.Payload{}, false
	}
	return FormatClosedOrMergedPayload(repo, prNumber, fallbackTitle, fallbackAuthor, detail)
}

func (c *Client) FetchLatestIssueActivity(ctx context.Context, repo string, issueNumber int, issueTitle, reason string) push.Payload {
	shortRepo := shortRepoName(repo)
	tag := fmt.Sprintf("gh-issue:%s#%d", repo, issueNumber)
	cleanTitle := cleanSnippet(issueTitle, 80)

	if c.token != "" {
		var comments []IssueComment
		cPath := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repo, issueNumber)
		linkHdr, err := c.ghFetchWithLink(ctx, cPath, 5*time.Second, &comments)
		if err == nil {
			if m := linkLastRe.FindStringSubmatch(linkHdr); len(m) == 2 && m[1] != cPath {
				var lastPage []IssueComment
				if lerr := c.ghFetch(ctx, m[1], 5*time.Second, &lastPage); lerr == nil && len(lastPage) > 0 {
					comments = lastPage
				}
			}
			if len(comments) > 0 {
				latest := comments[len(comments)-1]
				actor := "someone"
				if latest.User != nil && latest.User.Login != "" {
					actor = latest.User.Login
				}
				snippet := cleanSnippet(latest.Body, 110)
				if snippet != "" {
					return push.Payload{
						Title: fmt.Sprintf("Issue Comment · %s #%d", shortRepo, issueNumber),
						Body:  fmt.Sprintf("@%s on %q: %q", actor, cleanTitle, snippet),
						Tag:   tag,
						URL:   "/?tab=github",
					}
				}
			}
		}
	}

	prefix := "Issue Updated"
	if reason != "" {
		prefix = fmt.Sprintf("Issue (%s)", reason)
	}
	return push.Payload{
		Title: fmt.Sprintf("%s · %s #%d", prefix, shortRepo, issueNumber),
		Body:  cleanTitle,
		Tag:   tag,
		URL:   "/?tab=github",
	}
}
