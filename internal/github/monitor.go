package github

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/domain"
	"opsdeck/internal/push"
)

const (
	MaxSeenKeys  = 400
	StateVersion = 2
)

var (
	prURLNumRe    = regexp.MustCompile(`/pull/(\d+)`)
	issueURLNumRe = regexp.MustCompile(`/issues/(\d+)`)
)

type WatchState struct {
	Version int               `json:"version,omitempty"`
	Seeded  bool              `json:"seeded"`
	Seen    map[string]string `json:"seen"`
	OpenPrs map[string]string `json:"openPrs,omitempty"`
}

type EventKind string

const (
	KindPRNew         EventKind = "pr_new"
	KindPRUpdated     EventKind = "pr_updated"
	KindPRReviewReq   EventKind = "pr_review_requested"
	KindPRVanished    EventKind = "pr_vanished"
	KindNotifPR       EventKind = "notif_pr"
	KindNotifIssue    EventKind = "notif_issue"
	KindNotifOther    EventKind = "notif_other"
	KindIssueUpdate   EventKind = "issue_update"
	KindCIFailed      EventKind = "ci_failed"
)

type DetectedEvent struct {
	Kind          EventKind
	Repo          string
	Number        int
	Title         string
	Author        string
	Reason        string
	PrevUpdatedAt string
	Fallback      push.Payload
}

func getAllOpenPrs(summary domain.GitHubSummary) []domain.GitHubPrItem {
	if len(summary.OpenPrs) > 0 {
		return summary.OpenPrs
	}
	combined := make([]domain.GitHubPrItem, 0, len(summary.ReviewRequests)+len(summary.AuthoredPrs))
	combined = append(combined, summary.ReviewRequests...)
	combined = append(combined, summary.AuthoredPrs...)
	return combined
}

func buildSeenMap(summary domain.GitHubSummary) (map[string]string, map[string]string) {
	m := make(map[string]string)
	openMap := make(map[string]string)
	for _, n := range summary.Notifications {
		m["notif:"+n.ID] = n.UpdatedAt
	}
	for _, pr := range getAllOpenPrs(summary) {
		rk := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
		m["pr:"+rk] = pr.UpdatedAt
		openMap[rk] = strings.TrimSpace(pr.Title)
		if pr.Kind == "review_requested" {
			m["review:"+rk] = pr.UpdatedAt
		}
	}
	for _, iss := range summary.Issues {
		m[fmt.Sprintf("issue:%s#%d", iss.Repo, iss.Number)] = iss.UpdatedAt
	}
	for _, run := range summary.WorkflowRuns {
		if run.Conclusion != nil && *run.Conclusion == "failure" {
			m[fmt.Sprintf("ci:%d", run.ID)] = run.UpdatedAt
		}
	}
	return m, openMap
}

func pruneSeen(seen map[string]string) map[string]string {
	if len(seen) <= MaxSeenKeys {
		return seen
	}
	type kv struct {
		k  string
		v  string
		ts int64
	}
	entries := make([]kv, 0, len(seen))
	for k, v := range seen {
		entries = append(entries, kv{k: k, v: v, ts: parseTimeUnix(v)})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ts > entries[j].ts
	})
	out := make(map[string]string, MaxSeenKeys)
	for _, e := range entries[:MaxSeenKeys] {
		out[e.k] = e.v
	}
	return out
}

func parseTrailingNumber(re *regexp.Regexp, rawURL string) int {
	if m := re.FindStringSubmatch(rawURL); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func splitRepoNumKey(rk string) (string, int, bool) {
	idx := strings.LastIndexByte(rk, '#')
	if idx <= 0 || idx+1 >= len(rk) {
		return "", 0, false
	}
	n, err := strconv.Atoi(rk[idx+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return rk[:idx], n, true
}

func DiffEventsDetailed(prev WatchState, summary domain.GitHubSummary) (WatchState, []DetectedEvent, bool) {
	if !summary.Reachable {
		return prev, nil, false
	}

	currentMap, currentOpen := buildSeenMap(summary)
	if !prev.Seeded || prev.Version != StateVersion {
		merged := make(map[string]string, len(prev.Seen)+len(currentMap))
		for k, v := range prev.Seen {
			merged[k] = v
		}
		for k, v := range currentMap {
			merged[k] = v
		}
		return WatchState{
			Version: StateVersion,
			Seeded:  true,
			Seen:    pruneSeen(merged),
			OpenPrs: currentOpen,
		}, nil, true
	}

	events := make([]DetectedEvent, 0)
	covered := make(map[string]bool)

	for _, n := range summary.Notifications {
		key := "notif:" + n.ID
		if prev.Seen[key] == n.UpdatedAt {
			continue
		}
		cleanTitle := strings.TrimSpace(n.Title)
		covered[n.Repo+"::"+cleanTitle] = true
		shortRepo := shortRepoName(n.Repo)

		kind := KindNotifOther
		num := 0
		switch n.Type {
		case "PullRequest":
			if parsed := parseTrailingNumber(prURLNumRe, n.URL); parsed > 0 {
				kind = KindNotifPR
				num = parsed
			}
		case "Issue":
			if parsed := parseTrailingNumber(issueURLNumRe, n.URL); parsed > 0 {
				kind = KindNotifIssue
				num = parsed
			}
		}

		events = append(events, DetectedEvent{
			Kind:          kind,
			Repo:          n.Repo,
			Number:        num,
			Title:         cleanTitle,
			Reason:        n.Reason,
			PrevUpdatedAt: prev.Seen[key],
			Fallback: push.Payload{
				Title: fmt.Sprintf("GitHub (%s) · %s", n.Reason, shortRepo),
				Body:  fmt.Sprintf("%s: %s", n.Type, cleanTitle),
				Tag:   "gh-" + key,
				URL:   "/?tab=github",
			},
		})
	}

	for _, pr := range getAllOpenPrs(summary) {
		rk := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
		prKey := "pr:" + rk
		reviewKey := "review:" + rk
		prevUpdated, hasPrev := prev.Seen[prKey]
		isNewPr := !hasPrev
		isUpdated := !hasPrev || prevUpdated != pr.UpdatedAt
		isNewReview := pr.Kind == "review_requested" && prev.Seen[reviewKey] != pr.UpdatedAt

		if !isUpdated && !isNewReview {
			continue
		}
		cleanTitle := strings.TrimSpace(pr.Title)
		if covered[pr.Repo+"::"+cleanTitle] {
			continue
		}
		covered[pr.Repo+"::"+cleanTitle] = true
		shortRepo := shortRepoName(pr.Repo)

		var evKind EventKind
		var title string
		if isNewReview {
			evKind = KindPRReviewReq
			title = fmt.Sprintf("GitHub Review Requested: %s #%d", pr.Repo, pr.Number)
		} else if isNewPr {
			evKind = KindPRNew
			title = fmt.Sprintf("GitHub New PR: %s #%d", pr.Repo, pr.Number)
		} else {
			evKind = KindPRUpdated
			title = fmt.Sprintf("GitHub PR Updated: %s #%d", pr.Repo, pr.Number)
		}

		body := cleanTitle
		if pr.Author != "" {
			body = fmt.Sprintf("@%s: %s", pr.Author, cleanTitle)
		}
		_ = shortRepo

		events = append(events, DetectedEvent{
			Kind:          evKind,
			Repo:          pr.Repo,
			Number:        pr.Number,
			Title:         cleanTitle,
			Author:        pr.Author,
			PrevUpdatedAt: prevUpdated,
			Fallback: push.Payload{
				Title: title,
				Body:  body,
				Tag:   "gh-" + prKey,
				URL:   "/?tab=github",
			},
		})
	}

	// Detect PRs that vanished from current openPrs (merged or closed), only when prev.OpenPrs is already populated.
	if prev.OpenPrs != nil {
		for rk, prevTitle := range prev.OpenPrs {
			if _, stillOpen := currentOpen[rk]; stillOpen {
				continue
			}
			repo, num, ok := splitRepoNumKey(rk)
			if !ok {
				continue
			}
			cleanTitle := strings.TrimSpace(prevTitle)
			if covered[repo+"::"+cleanTitle] {
				continue
			}
			covered[repo+"::"+cleanTitle] = true
			events = append(events, DetectedEvent{
				Kind:   KindPRVanished,
				Repo:   repo,
				Number: num,
				Title:  cleanTitle,
				Fallback: push.Payload{
					Title: fmt.Sprintf("PR Closed · %s #%d", shortRepoName(repo), num),
					Body:  cleanSnippet(cleanTitle, 110),
					Tag:   "gh-pr:" + rk,
					URL:   "/?tab=github",
				},
			})
		}
	}

	for _, iss := range summary.Issues {
		key := fmt.Sprintf("issue:%s#%d", iss.Repo, iss.Number)
		if prev.Seen[key] == iss.UpdatedAt {
			continue
		}
		cleanTitle := strings.TrimSpace(iss.Title)
		if covered[iss.Repo+"::"+cleanTitle] {
			continue
		}
		covered[iss.Repo+"::"+cleanTitle] = true
		events = append(events, DetectedEvent{
			Kind:          KindIssueUpdate,
			Repo:          iss.Repo,
			Number:        iss.Number,
			Title:         cleanTitle,
			PrevUpdatedAt: prev.Seen[key],
			Fallback: push.Payload{
				Title: fmt.Sprintf("Issue Updated · %s #%d", shortRepoName(iss.Repo), iss.Number),
				Body:  cleanTitle,
				Tag:   "gh-" + key,
				URL:   "/?tab=github",
			},
		})
	}

	for _, run := range summary.WorkflowRuns {
		if run.Conclusion == nil || *run.Conclusion != "failure" {
			continue
		}
		key := fmt.Sprintf("ci:%d", run.ID)
		if prev.Seen[key] == run.UpdatedAt {
			continue
		}
		events = append(events, DetectedEvent{
			Kind:   KindCIFailed,
			Repo:   run.Repo,
			Number: 0,
			Fallback: push.Payload{
				Title: fmt.Sprintf("CI Failed · %s", shortRepoName(run.Repo)),
				Body:  fmt.Sprintf("%s failed on branch %s", run.Name, run.Branch),
				Tag:   "gh-" + key,
				URL:   "/?tab=github",
			},
		})
	}

	merged := make(map[string]string, len(prev.Seen)+len(currentMap))
	for k, v := range prev.Seen {
		merged[k] = v
	}
	for k, v := range currentMap {
		merged[k] = v
	}
	return WatchState{
		Version: StateVersion,
		Seeded:  true,
		Seen:    pruneSeen(merged),
		OpenPrs: currentOpen,
	}, events, true
}

func DiffEvents(prev WatchState, summary domain.GitHubSummary) (WatchState, []push.Payload, bool) {
	next, detected, changed := DiffEventsDetailed(prev, summary)
	if len(detected) == 0 {
		return next, nil, changed
	}
	payloads := make([]push.Payload, len(detected))
	for i, ev := range detected {
		payloads[i] = ev.Fallback
	}
	return next, payloads, changed
}

type Watcher struct {
	stateFile string
	mu        sync.Mutex
}

func NewWatcher(dataDir string) *Watcher {
	return &Watcher{
		stateFile: filepath.Join(dataDir, "github-watch-state.json"),
	}
}

func (w *Watcher) readState() WatchState {
	raw, err := os.ReadFile(w.stateFile)
	if err != nil {
		return WatchState{Version: StateVersion, Seeded: false, Seen: make(map[string]string)}
	}
	var parsed WatchState
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return WatchState{Version: StateVersion, Seeded: false, Seen: make(map[string]string)}
	}
	if parsed.Seen == nil {
		parsed.Seen = make(map[string]string)
	}
	return parsed
}

func (w *Watcher) writeState(state WatchState) error {
	if err := os.MkdirAll(filepath.Dir(w.stateFile), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(w.stateFile, data, 0o600)
}

func (w *Watcher) enrichEvents(ctx context.Context, ghClient *Client, detected []DetectedEvent) []push.Payload {
	if len(detected) == 0 {
		return nil
	}
	enrichCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Cap enrichment concurrency to first 5 events to stay gentle on GitHub API quotas.
	limit := len(detected)
	if limit > 5 {
		limit = 5
	}

	resolved := make([]*push.Payload, len(detected))
	var wg sync.WaitGroup
	for i := 0; i < limit; i++ {
		idx := i
		ev := detected[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ghClient == nil {
				p := ev.Fallback
				resolved[idx] = &p
				return
			}
			switch ev.Kind {
			case KindPRNew:
				p := ghClient.FetchNewPRNotification(enrichCtx, ev.Repo, ev.Number, ev.Title, ev.Author)
				resolved[idx] = &p
			case KindPRUpdated, KindNotifPR:
				p := ghClient.FetchLatestPRActivity(enrichCtx, ev.Repo, ev.Number, ev.Title, ev.Author, ev.PrevUpdatedAt, ev.Reason)
				resolved[idx] = &p
			case KindPRReviewReq:
				p := ghClient.FetchLatestPRActivity(enrichCtx, ev.Repo, ev.Number, ev.Title, ev.Author, ev.PrevUpdatedAt, "review_requested")
				resolved[idx] = &p
			case KindPRVanished:
				if p, ok := ghClient.EnrichPRClosedOrMerged(enrichCtx, ev.Repo, ev.Number, ev.Title, ev.Author); ok {
					resolved[idx] = &p
				}
			case KindIssueUpdate, KindNotifIssue:
				p := ghClient.FetchLatestIssueActivity(enrichCtx, ev.Repo, ev.Number, ev.Title, ev.Reason)
				resolved[idx] = &p
			default:
				p := ev.Fallback
				resolved[idx] = &p
			}
		}()
	}
	wg.Wait()

	out := make([]push.Payload, 0, len(detected))
	for i, ev := range detected {
		if i < limit {
			if resolved[i] != nil {
				out = append(out, *resolved[i])
			}
			// Notice: if KindPRVanished had resolved[i] == nil (e.g. still open or error), skip false close notification.
		} else if ev.Kind != KindPRVanished {
			out = append(out, ev.Fallback)
		}
	}
	return out
}

func (w *Watcher) ProcessAndPush(ctx context.Context, ghClient *Client, summary domain.GitHubSummary, pushMgr *push.Manager) error {
	w.mu.Lock()
	prev := w.readState()
	nextState, detected, changed := DiffEventsDetailed(prev, summary)
	if changed {
		if err := w.writeState(nextState); err != nil {
			w.mu.Unlock()
			return err
		}
	}
	w.mu.Unlock()

	if len(detected) == 0 {
		return nil
	}

	events := w.enrichEvents(ctx, ghClient, detected)
	if len(events) == 0 {
		return nil
	}

	if len(events) <= 4 {
		for _, ev := range events {
			_, _ = pushMgr.SendToAll(ev)
		}
		return nil
	}

	for _, ev := range events[:3] {
		_, _ = pushMgr.SendToAll(ev)
	}
	_, _ = pushMgr.SendToAll(push.Payload{
		Title: fmt.Sprintf("GitHub: +%d more updates", len(events)-3),
		Body:  "Open GitHub tab in OpsDeck to view all PRs, reviews, and alerts.",
		Tag:   "gh-batch-summary",
		URL:   "/?tab=github",
	})
	return nil
}
