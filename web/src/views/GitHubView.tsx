import { useState } from 'react';
import { formatRelativeTime } from '../lib/format';
import type { GitHubSummary } from '../lib/types';
import { EmptyNotice, ErrorNotice } from '../components/StateNotice';
import { CiStatusIcon, StatusBadge } from '../components/StatusBadge';

interface GitHubViewProps {
  github: GitHubSummary;
  onRefresh: () => void;
}

type GitHubSubTab = 'prs' | 'actions' | 'issues' | 'notifications';
type PrFilter = 'all' | 'authored' | 'review_requested' | 'repo_open';

export function GitHubView({ github, onRefresh }: GitHubViewProps) {
  const [subTab, setSubTab] = useState<GitHubSubTab>('prs');
  const [prFilter, setPrFilter] = useState<PrFilter>('all');

  if (!github.reachable) {
    return (
      <div className="space-y-4">
        <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">GitHub</h1>
        <ErrorNotice
          title="Unable to query GitHub CLI"
          message={github.error ?? 'Verify gh auth status on your Mac.'}
          onRetry={onRefresh}
        />
      </div>
    );
  }

  const allPrs = github.openPrs?.length ? github.openPrs : [...github.reviewRequests, ...github.authoredPrs];
  const filteredPrs = prFilter === 'all' ? allPrs : allPrs.filter((pr) => pr.kind === prFilter);
  const prFilterOptions: Array<{ id: PrFilter; label: string; count: number }> = [
    { id: 'all', label: 'All', count: allPrs.length },
    { id: 'authored', label: 'Mine', count: allPrs.filter((p) => p.kind === 'authored').length },
    { id: 'review_requested', label: 'Review requested', count: allPrs.filter((p) => p.kind === 'review_requested').length },
    { id: 'repo_open', label: 'Others', count: allPrs.filter((p) => p.kind === 'repo_open').length },
  ];
  const tabs: Array<{ id: GitHubSubTab; label: string; count: number }> = [
    { id: 'prs', label: 'Pull Requests', count: allPrs.length },
    { id: 'actions', label: 'Actions CI', count: github.workflowRuns.length },
    { id: 'issues', label: 'Issues', count: github.issues.length },
    { id: 'notifications', label: 'Notifications', count: github.notifications.length },
  ];

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight text-[#f7f8f8]">GitHub</h1>
          <p className="mt-1 text-sm text-[#8a8f98]">
            Signed in as <span className="font-mono text-[#d0d6e0]">@{github.account}</span> · tracking all open PRs across your repos.
          </p>
        </div>
      </header>

      <div className="flex flex-wrap items-center gap-2" role="tablist" aria-label="GitHub sections">
        {tabs.map((tab) => {
          const active = tab.id === subTab;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => setSubTab(tab.id)}
              className={`tap-target inline-flex items-center gap-2 rounded-md border px-3.5 text-xs font-medium transition-colors ${
                active
                  ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                  : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
              }`}
            >
              <span>{tab.label}</span>
              <span className="font-mono tabular-nums text-[#8a8f98]">{tab.count}</span>
            </button>
          );
        })}
      </div>

      {subTab === 'prs' && (
        <section className="space-y-3" aria-label="Open pull requests">
          {allPrs.length > 0 && (
            <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Filter pull requests">
              {prFilterOptions.map((opt) => {
                const active = opt.id === prFilter;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setPrFilter(opt.id)}
                    className={`tap-target inline-flex items-center gap-1.5 rounded-md border px-3 text-xs font-medium transition-colors ${
                      active
                        ? 'border-[#5e6ad2] bg-[#1c1c1f] text-[#f7f8f8]'
                        : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#141516]'
                    }`}
                  >
                    <span>{opt.label}</span>
                    <span className="font-mono tabular-nums text-[#8a8f98]">{opt.count}</span>
                  </button>
                );
              })}
            </div>
          )}

          {filteredPrs.length === 0 ? (
            <EmptyNotice
              title="No open pull requests"
              description={
                allPrs.length === 0
                  ? 'No open pull requests were found across your accessible repositories.'
                  : 'No open pull requests match the selected filter.'
              }
              actionLabel={allPrs.length === 0 ? 'Refresh GitHub' : 'Show all PRs'}
              onAction={allPrs.length === 0 ? onRefresh : () => setPrFilter('all')}
            />
          ) : (
            <div className="space-y-2.5">
              {filteredPrs.map((pr) => (
                <a
                  key={`${pr.repo}-${pr.number}`}
                  href={pr.url}
                  target="_blank"
                  rel="noreferrer"
                  className="surface-card p-4 block hover:bg-[#141516] transition-colors"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2 min-w-0">
                      <span className="font-mono text-xs text-[#4ea7fc] break-all">
                        {pr.repo} #{pr.number}
                      </span>
                      {pr.author && (
                        <span className="font-mono text-xs text-[#8a8f98]">@{pr.author}</span>
                      )}
                      <StatusBadge
                        label={
                          pr.kind === 'review_requested'
                            ? 'Review requested'
                            : pr.isDraft
                              ? 'Draft'
                              : pr.kind === 'authored'
                                ? 'Yours'
                                : 'Open'
                        }
                        tone={
                          pr.kind === 'review_requested'
                            ? 'yellow'
                            : pr.isDraft
                              ? 'neutral'
                              : pr.kind === 'authored'
                                ? 'green'
                                : 'blue'
                        }
                      />
                    </div>
                    <span className="font-mono text-xs text-[#8a8f98]">
                      {formatRelativeTime(pr.updatedAt)}
                    </span>
                  </div>
                  <p className="mt-1.5 text-sm font-medium text-[#f7f8f8]">{pr.title}</p>
                </a>
              ))}
            </div>
          )}
        </section>
      )}

      {subTab === 'actions' && (
        <section className="space-y-2.5" aria-label="Recent GitHub Actions runs">
          {github.workflowRuns.length === 0 ? (
            <EmptyNotice
              title="No recent workflow runs"
              description="No GitHub Actions runs were returned for your recently pushed repositories."
              actionLabel="Refresh GitHub"
              onAction={onRefresh}
            />
          ) : (
            github.workflowRuns.map((run) => (
              <a
                key={run.id}
                href={run.url}
                target="_blank"
                rel="noreferrer"
                className="surface-card p-4 flex items-center justify-between gap-3 hover:bg-[#141516] transition-colors"
              >
                <div className="min-w-0 space-y-1">
                  <p className="text-sm font-medium text-[#f7f8f8] truncate">
                    {run.repo} · {run.name}
                  </p>
                  <p className="font-mono text-xs text-[#8a8f98]">
                    branch {run.branch} · {formatRelativeTime(run.updatedAt)}
                  </p>
                </div>
                <CiStatusIcon status={run.status} conclusion={run.conclusion} />
              </a>
            ))
          )}
        </section>
      )}

      {subTab === 'issues' && (
        <section className="space-y-2.5" aria-label="Open GitHub issues">
          {github.issues.length === 0 ? (
            <EmptyNotice
              title="No open issues involving you"
              description="No active issues matched --involves=@me."
              actionLabel="Refresh GitHub"
              onAction={onRefresh}
            />
          ) : (
            github.issues.map((issue) => (
              <a
                key={`${issue.repo}-${issue.number}`}
                href={issue.url}
                target="_blank"
                rel="noreferrer"
                className="surface-card p-4 block hover:bg-[#141516] transition-colors"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono text-xs text-[#4ea7fc]">
                    {issue.repo} #{issue.number}
                  </span>
                  <span className="font-mono text-xs text-[#8a8f98]">
                    {formatRelativeTime(issue.updatedAt)}
                  </span>
                </div>
                <p className="mt-1.5 text-sm font-medium text-[#f7f8f8]">{issue.title}</p>
              </a>
            ))
          )}
        </section>
      )}

      {subTab === 'notifications' && (
        <section className="space-y-2.5" aria-label="Unread GitHub notifications">
          {github.notifications.length === 0 ? (
            <EmptyNotice
              title="Notifications inbox is clear"
              description="No unread GitHub mentions, review pings, or thread updates right now."
              actionLabel="Refresh GitHub"
              onAction={onRefresh}
            />
          ) : (
            github.notifications.map((n) => (
              <a
                key={n.id}
                href={n.url}
                target="_blank"
                rel="noreferrer"
                className="surface-card p-4 block hover:bg-[#141516] transition-colors"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="font-mono text-xs text-[#4ea7fc]">{n.repo}</span>
                    <StatusBadge label={n.reason} tone="blue" />
                  </div>
                  <span className="font-mono text-xs text-[#8a8f98]">
                    {formatRelativeTime(n.updatedAt)}
                  </span>
                </div>
                <p className="mt-1.5 text-sm font-medium text-[#f7f8f8]">{n.title}</p>
              </a>
            ))
          )}
        </section>
      )}
    </div>
  );
}
