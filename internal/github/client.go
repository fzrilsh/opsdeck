package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/domain"
)

type Client struct {
	account    string
	token      string
	httpClient *http.Client
}

func NewClient(account, token string) *Client {
	if strings.TrimSpace(account) == "" {
		account = "fzrilsh"
	}
	return &Client{
		account:    strings.TrimSpace(account),
		token:      strings.TrimSpace(token),
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func apiURLToWebURL(subjectURL, repo string) string {
	if subjectURL == "" {
		return "https://github.com/" + repo
	}
	s := strings.Replace(subjectURL, "https://api.github.com/repos/", "https://github.com/", 1)
	s = strings.Replace(s, "/pulls/", "/pull/", 1)
	return s
}

func repoFromAPIURL(repoURL string) string {
	return strings.TrimPrefix(repoURL, "https://api.github.com/repos/")
}

func parseTimeUnix(iso string) int64 {
	if t, err := time.Parse(time.RFC3339, iso); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339Nano, iso); err == nil {
		return t.UnixMilli()
	}
	return 0
}

func (c *Client) ghFetch(ctx context.Context, path string, timeout time.Duration, dest any) error {
	_, err := c.ghFetchWithLink(ctx, path, timeout, dest)
	return err
}

func (c *Client) ghFetchWithLink(ctx context.Context, path string, timeout time.Duration, dest any) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://api.github.com"+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "OpsDeck")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 120 {
			snippet = snippet[:120]
		}
		if snippet != "" {
			return "", fmt.Errorf("GitHub REST HTTP %d: %s", resp.StatusCode, snippet)
		}
		return "", fmt.Errorf("GitHub REST HTTP %d", resp.StatusCode)
	}
	return resp.Header.Get("Link"), json.Unmarshal(body, dest)
}

type restSearchResp struct {
	Items []restSearchItem `json:"items"`
}

type restSearchItem struct {
	Number        int    `json:"number"`
	Title         string `json:"title"`
	RepositoryURL string `json:"repository_url"`
	HTMLURL       string `json:"html_url"`
	UpdatedAt     string `json:"updated_at"`
	Draft         bool   `json:"draft"`
	User          *struct {
		Login string `json:"login"`
	} `json:"user"`
}

type restRepo struct {
	FullName        string `json:"full_name"`
	PushedAt        string `json:"pushed_at"`
	Archived        bool   `json:"archived"`
	OpenIssuesCount int    `json:"open_issues_count"`
	Owner           *struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type restPullItem struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	HTMLURL   string `json:"html_url"`
	UpdatedAt string `json:"updated_at"`
	Draft     bool   `json:"draft"`
	User      *struct {
		Login string `json:"login"`
	} `json:"user"`
	RequestedReviewers []struct {
		Login string `json:"login"`
	} `json:"requested_reviewers"`
}

type restNotification struct {
	ID         string `json:"id"`
	Reason     string `json:"reason"`
	UpdatedAt  string `json:"updated_at"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Subject struct {
		Title string  `json:"title"`
		Type  string  `json:"type"`
		URL   *string `json:"url"`
	} `json:"subject"`
}

type restWorkflowRunsResp struct {
	WorkflowRuns []struct {
		ID         int64   `json:"id"`
		Name       string  `json:"name"`
		HeadBranch string  `json:"head_branch"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
		UpdatedAt  string  `json:"updated_at"`
		HTMLURL    string  `json:"html_url"`
	} `json:"workflow_runs"`
}

var prKindPriority = map[string]int{
	"review_requested": 3,
	"authored":         2,
	"repo_open":        1,
}

func mergeOpenPrs(items []domain.GitHubPrItem) []domain.GitHubPrItem {
	m := make(map[string]domain.GitHubPrItem, len(items))
	for _, item := range items {
		item.Title = strings.TrimSpace(item.Title)
		key := fmt.Sprintf("%s#%d", item.Repo, item.Number)
		existing, exists := m[key]
		if !exists {
			m[key] = item
			continue
		}
		nextPri := prKindPriority[item.Kind]
		prevPri := prKindPriority[existing.Kind]
		if nextPri > prevPri || (nextPri == prevPri && parseTimeUnix(item.UpdatedAt) > parseTimeUnix(existing.UpdatedAt)) {
			if item.Author == "unknown" && existing.Author != "" {
				item.Author = existing.Author
			}
			m[key] = item
		}
	}

	out := make([]domain.GitHubPrItem, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return parseTimeUnix(out[i].UpdatedAt) > parseTimeUnix(out[j].UpdatedAt)
	})
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

func emptySummary(account string, errMsg *string, now string) domain.GitHubSummary {
	return domain.GitHubSummary{
		Account:        account,
		Reachable:      false,
		Error:          errMsg,
		AuthoredPrs:    make([]domain.GitHubPrItem, 0),
		ReviewRequests: make([]domain.GitHubPrItem, 0),
		OpenPrs:        make([]domain.GitHubPrItem, 0),
		Issues:         make([]domain.GitHubIssueItem, 0),
		WorkflowRuns:   make([]domain.GitHubWorkflowRun, 0),
		Notifications:  make([]domain.GitHubNotificationItem, 0),
		CollectedAt:    now,
	}
}

func (c *Client) Collect(ctx context.Context) domain.GitHubSummary {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if c.token == "" {
		msg := "GITHUB_TOKEN is not configured"
		return emptySummary(c.account, &msg, now)
	}

	var (
		authoredResp  restSearchResp
		reviewResp    restSearchResp
		ownedRepoResp restSearchResp
		issuesResp    restSearchResp
		notifResp     []restNotification
		reposResp     []restRepo

		errAuthored, errReview, errOwned, errIssues, errNotif, errRepos error
	)

	var wg sync.WaitGroup
	wg.Add(6)
	go func() {
		defer wg.Done()
		errAuthored = c.ghFetch(ctx, "/search/issues?q="+url.QueryEscape("is:pr is:open author:"+c.account)+"&sort=updated&order=desc&per_page=15", 12*time.Second, &authoredResp)
	}()
	go func() {
		defer wg.Done()
		errReview = c.ghFetch(ctx, "/search/issues?q="+url.QueryEscape("is:pr is:open review-requested:"+c.account)+"&sort=updated&order=desc&per_page=15", 12*time.Second, &reviewResp)
	}()
	go func() {
		defer wg.Done()
		errOwned = c.ghFetch(ctx, "/search/issues?q="+url.QueryEscape("is:pr is:open user:"+c.account)+"&sort=updated&order=desc&per_page=25", 12*time.Second, &ownedRepoResp)
	}()
	go func() {
		defer wg.Done()
		errIssues = c.ghFetch(ctx, "/search/issues?q="+url.QueryEscape("is:issue is:open involves:"+c.account)+"&sort=updated&order=desc&per_page=12", 12*time.Second, &issuesResp)
	}()
	go func() {
		defer wg.Done()
		errNotif = c.ghFetch(ctx, "/notifications?per_page=15&all=false", 10*time.Second, &notifResp)
	}()
	go func() {
		defer wg.Done()
		errRepos = c.ghFetch(ctx, "/user/repos?affiliation=owner,collaborator,organization_member&sort=pushed&direction=desc&per_page=30", 10*time.Second, &reposResp)
	}()
	wg.Wait()

	if errAuthored != nil && errReview != nil && errOwned != nil && errRepos != nil {
		msg := errAuthored.Error()
		return emptySummary(c.account, &msg, now)
	}

	accountLower := strings.ToLower(c.account)

	authoredPrs := make([]domain.GitHubPrItem, 0, len(authoredResp.Items))
	if errAuthored == nil {
		for _, pr := range authoredResp.Items {
			author := c.account
			if pr.User != nil && pr.User.Login != "" {
				author = pr.User.Login
			}
			authoredPrs = append(authoredPrs, domain.GitHubPrItem{
				Number:    pr.Number,
				Title:     pr.Title,
				Repo:      repoFromAPIURL(pr.RepositoryURL),
				Author:    author,
				URL:       pr.HTMLURL,
				UpdatedAt: pr.UpdatedAt,
				IsDraft:   pr.Draft,
				Kind:      "authored",
			})
		}
	}

	reviewRequests := make([]domain.GitHubPrItem, 0, len(reviewResp.Items))
	if errReview == nil {
		for _, pr := range reviewResp.Items {
			author := "unknown"
			if pr.User != nil && pr.User.Login != "" {
				author = pr.User.Login
			}
			reviewRequests = append(reviewRequests, domain.GitHubPrItem{
				Number:    pr.Number,
				Title:     pr.Title,
				Repo:      repoFromAPIURL(pr.RepositoryURL),
				Author:    author,
				URL:       pr.HTMLURL,
				UpdatedAt: pr.UpdatedAt,
				IsDraft:   pr.Draft,
				Kind:      "review_requested",
			})
		}
	}

	ownedRepoPrs := make([]domain.GitHubPrItem, 0, len(ownedRepoResp.Items))
	if errOwned == nil {
		for _, pr := range ownedRepoResp.Items {
			author := "unknown"
			if pr.User != nil && pr.User.Login != "" {
				author = pr.User.Login
			}
			kind := "repo_open"
			if strings.ToLower(author) == accountLower {
				kind = "authored"
			}
			ownedRepoPrs = append(ownedRepoPrs, domain.GitHubPrItem{
				Number:    pr.Number,
				Title:     pr.Title,
				Repo:      repoFromAPIURL(pr.RepositoryURL),
				Author:    author,
				URL:       pr.HTMLURL,
				UpdatedAt: pr.UpdatedAt,
				IsDraft:   pr.Draft,
				Kind:      kind,
			})
		}
	}

	collabRepoPrs := make([]domain.GitHubPrItem, 0)
	workflowRuns := make([]domain.GitHubWorkflowRun, 0)

	if errRepos == nil {
		nonOwned := make([]restRepo, 0, 8)
		for _, r := range reposResp {
			ownerLogin := ""
			if r.Owner != nil {
				ownerLogin = strings.ToLower(r.Owner.Login)
			}
			if !r.Archived && r.OpenIssuesCount > 0 && ownerLogin != accountLower {
				nonOwned = append(nonOwned, r)
				if len(nonOwned) == 8 {
					break
				}
			}
		}

		actionRepos := reposResp
		if len(actionRepos) > 5 {
			actionRepos = actionRepos[:5]
		}

		var mu sync.Mutex
		var subWg sync.WaitGroup
		for _, r := range nonOwned {
			repo := r
			subWg.Add(1)
			go func() {
				defer subWg.Done()
				var pulls []restPullItem
				if err := c.ghFetch(ctx, fmt.Sprintf("/repos/%s/pulls?state=open&sort=updated&direction=desc&per_page=10", repo.FullName), 8*time.Second, &pulls); err != nil {
					return
				}
				items := make([]domain.GitHubPrItem, 0, len(pulls))
				for _, pr := range pulls {
					author := "unknown"
					if pr.User != nil && pr.User.Login != "" {
						author = pr.User.Login
					}
					isReview := false
					for _, u := range pr.RequestedReviewers {
						if strings.ToLower(u.Login) == accountLower {
							isReview = true
							break
						}
					}
					kind := "repo_open"
					if isReview {
						kind = "review_requested"
					} else if strings.ToLower(author) == accountLower {
						kind = "authored"
					}
					items = append(items, domain.GitHubPrItem{
						Number:    pr.Number,
						Title:     pr.Title,
						Repo:      repo.FullName,
						Author:    author,
						URL:       pr.HTMLURL,
						UpdatedAt: pr.UpdatedAt,
						IsDraft:   pr.Draft,
						Kind:      kind,
					})
				}
				mu.Lock()
				collabRepoPrs = append(collabRepoPrs, items...)
				mu.Unlock()
			}()
		}

		for _, r := range actionRepos {
			repo := r
			subWg.Add(1)
			go func() {
				defer subWg.Done()
				var parsed restWorkflowRunsResp
				if err := c.ghFetch(ctx, fmt.Sprintf("/repos/%s/actions/runs?per_page=3", repo.FullName), 8*time.Second, &parsed); err != nil {
					return
				}
				items := make([]domain.GitHubWorkflowRun, 0, len(parsed.WorkflowRuns))
				for _, run := range parsed.WorkflowRuns {
					items = append(items, domain.GitHubWorkflowRun{
						ID:         run.ID,
						Name:       run.Name,
						Repo:       repo.FullName,
						Branch:     run.HeadBranch,
						Status:     run.Status,
						Conclusion: run.Conclusion,
						UpdatedAt:  run.UpdatedAt,
						URL:        run.HTMLURL,
					})
				}
				mu.Lock()
				workflowRuns = append(workflowRuns, items...)
				mu.Unlock()
			}()
		}
		subWg.Wait()

		sort.Slice(workflowRuns, func(i, j int) bool {
			return parseTimeUnix(workflowRuns[i].UpdatedAt) > parseTimeUnix(workflowRuns[j].UpdatedAt)
		})
		if len(workflowRuns) > 15 {
			workflowRuns = workflowRuns[:15]
		}
	}

	allMerged := make([]domain.GitHubPrItem, 0, len(reviewRequests)+len(authoredPrs)+len(ownedRepoPrs)+len(collabRepoPrs))
	allMerged = append(allMerged, reviewRequests...)
	allMerged = append(allMerged, authoredPrs...)
	allMerged = append(allMerged, ownedRepoPrs...)
	allMerged = append(allMerged, collabRepoPrs...)
	openPrs := mergeOpenPrs(allMerged)

	issues := make([]domain.GitHubIssueItem, 0, len(issuesResp.Items))
	if errIssues == nil {
		for _, iss := range issuesResp.Items {
			issues = append(issues, domain.GitHubIssueItem{
				Number:    iss.Number,
				Title:     iss.Title,
				Repo:      repoFromAPIURL(iss.RepositoryURL),
				URL:       iss.HTMLURL,
				UpdatedAt: iss.UpdatedAt,
			})
		}
	}

	notifications := make([]domain.GitHubNotificationItem, 0, len(notifResp))
	if errNotif == nil {
		for _, n := range notifResp {
			subURL := ""
			if n.Subject.URL != nil {
				subURL = *n.Subject.URL
			}
			notifications = append(notifications, domain.GitHubNotificationItem{
				ID:        n.ID,
				Reason:    n.Reason,
				Title:     n.Subject.Title,
				Type:      n.Subject.Type,
				Repo:      n.Repository.FullName,
				UpdatedAt: n.UpdatedAt,
				URL:       apiURLToWebURL(subURL, n.Repository.FullName),
			})
		}
	}

	return domain.GitHubSummary{
		Account:        c.account,
		Reachable:      true,
		Error:          nil,
		AuthoredPrs:    authoredPrs,
		ReviewRequests: reviewRequests,
		OpenPrs:        openPrs,
		Issues:         issues,
		WorkflowRuns:   workflowRuns,
		Notifications:  notifications,
		CollectedAt:    now,
	}
}
