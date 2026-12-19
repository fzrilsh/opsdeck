import type { ReactNode } from 'react';
import type { TabId } from '../lib/types';
import {
  IconArchive,
  IconBell,
  IconBot,
  IconGitBranch,
  IconKey,
  IconLock,
  IconOverview,
  IconPlug,
  IconRefresh,
  IconServer,
  IconSparkles,
} from './Icons';

interface NavItem {
  id: TabId;
  label: string;
  shortLabel: string;
  group: 'Monitor' | 'Workflow';
}

const NAV_ITEMS: NavItem[] = [
  { id: 'overview', label: 'Overview', shortLabel: 'Home', group: 'Monitor' },
  { id: 'prbot', label: 'PR Bot', shortLabel: 'PR Bot', group: 'Monitor' },
  { id: 'devices', label: 'Devices', shortLabel: 'Devices', group: 'Monitor' },
  { id: 'backup', label: 'Backup', shortLabel: 'Backup', group: 'Monitor' },
  { id: 'github', label: 'GitHub', shortLabel: 'GitHub', group: 'Workflow' },
  { id: 'agent', label: 'Agent', shortLabel: 'Agent', group: 'Workflow' },
];

function NavIcon({ id }: { id: TabId }) {
  switch (id) {
    case 'overview':
      return <IconOverview />;
    case 'prbot':
      return <IconBot />;
    case 'devices':
      return <IconServer />;
    case 'backup':
      return <IconArchive />;
    case 'github':
      return <IconGitBranch />;
    case 'agent':
      return <IconSparkles />;
  }
}

interface AppShellProps {
  activeTab: TabId;
  onSelectTab: (tab: TabId) => void;
  prEnabled?: boolean;
  refreshing: boolean;
  lastUpdated: string | null;
  alertCount: number;
  pushSubscribed: boolean;
  onOpenPushSettings: () => void;
  onOpenIntegrations: () => void;
  onOpenChangePin: () => void;
  onRefresh: () => void;
  onLock: () => void;
  children: ReactNode;
}

export function AppShell({
  activeTab,
  onSelectTab,
  prEnabled = true,
  refreshing,
  lastUpdated,
  alertCount,
  pushSubscribed,
  onOpenPushSettings,
  onOpenIntegrations,
  onOpenChangePin,
  onRefresh,
  onLock,
  children,
}: AppShellProps) {
  const visibleNavItems = prEnabled ? NAV_ITEMS : NAV_ITEMS.filter((n) => n.id !== 'prbot');
  const activeMeta = visibleNavItems.find((n) => n.id === activeTab) ?? visibleNavItems[0];
  const groups: Array<'Monitor' | 'Workflow'> = ['Monitor', 'Workflow'];
  const isAgentView = activeTab === 'agent';

  return (
    <div
      className={
        isAgentView
          ? 'h-dvh overflow-hidden bg-[#08090a] text-[#f7f8f8] flex flex-col md:flex-row'
          : 'min-h-dvh bg-[#08090a] text-[#f7f8f8] md:flex'
      }
    >
      {/* Desktop Sidebar */}
      <aside
        aria-label="Primary navigation"
        className="hidden md:flex md:w-56 md:shrink-0 md:flex-col md:border-r md:border-[#23252a] md:bg-[#0f1011] md:sticky md:top-0 md:h-dvh"
      >
        <div className="flex items-center justify-between border-b border-[#23252a] px-4 py-4">
          <span className="text-sm font-semibold tracking-tight text-[#f7f8f8]">OpsDeck</span>
          {alertCount > 0 && (
            <span className="rounded bg-[#eb5757]/15 border border-[#eb5757]/40 px-1.5 py-0.5 font-mono text-[11px] text-[#f7f8f8] tabular-nums">
              {alertCount}
            </span>
          )}
        </div>

        <nav className="flex-1 overflow-y-auto px-3 py-4 space-y-5">
          {groups.map((group) => (
            <div key={group} className="space-y-1">
              <p className="px-2.5 pb-1 text-xs font-medium text-[#8a8f98]">{group}</p>
              {visibleNavItems
                .filter((i) => i.group === group)
                .map((item) => {
                  const active = item.id === activeTab;
                  return (
                    <button
                      key={item.id}
                      type="button"
                      aria-current={active ? 'page' : undefined}
                      onClick={() => onSelectTab(item.id)}
                      className={`w-full min-h-[40px] flex items-center justify-between gap-2 rounded-md px-2.5 text-sm transition-colors text-left ${
                        active
                          ? 'bg-[#1c1c1f] text-[#f7f8f8] font-medium border border-[#34343a]'
                          : 'text-[#8a8f98] hover:bg-[#141516] hover:text-[#d0d6e0] border border-transparent'
                      }`}
                    >
                      <span className="flex items-center gap-2.5 min-w-0">
                        <NavIcon id={item.id} />
                        <span>{item.label}</span>
                      </span>
                    </button>
                  );
                })}
            </div>
          ))}
        </nav>

        <div className="border-t border-[#23252a] p-3 space-y-2.5">
          {lastUpdated && (
            <p className="px-1 font-mono text-[11px] text-[#8a8f98] tabular-nums">
              Synced {new Date(lastUpdated).toLocaleTimeString()}
            </p>
          )}
          <div className="grid grid-cols-5 gap-1.5">
            <button
              type="button"
              onClick={onRefresh}
              aria-label="Refresh telemetry"
              title="Refresh"
              className="min-h-[38px] inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconRefresh className={`size-4 ${refreshing ? 'animate-spin' : ''}`} />
            </button>
            <button
              type="button"
              onClick={onOpenIntegrations}
              aria-label="Integrations and PR Bot settings"
              title="Integrations"
              className="min-h-[38px] inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconPlug className="size-4" />
            </button>
            <button
              type="button"
              onClick={onOpenPushSettings}
              aria-label="Push notifications"
              title="Push notifications"
              className="relative min-h-[38px] inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconBell className="size-4" />
              {pushSubscribed && (
                <span
                  className="absolute top-1.5 right-1.5 size-1.5 rounded-full bg-[#27a644]"
                  aria-hidden="true"
                />
              )}
            </button>
            <button
              type="button"
              onClick={onOpenChangePin}
              aria-label="Change access PIN"
              title="Change PIN"
              className="min-h-[38px] inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconKey className="size-4" />
            </button>
            <button
              type="button"
              onClick={onLock}
              aria-label="Lock OpsDeck"
              title="Lock session"
              className="min-h-[38px] inline-flex items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
            >
              <IconLock className="size-4" />
            </button>
          </div>
        </div>
      </aside>

      {/* Main Column */}
      <div
        className={
          isAgentView
            ? 'flex-1 min-w-0 min-h-0 flex flex-col overflow-hidden'
            : 'flex-1 min-w-0 flex flex-col'
        }
      >
        {/* Mobile Header */}
        <header className="md:hidden sticky top-0 z-20 shrink-0 border-b border-[#23252a] bg-[#0f1011] px-4 py-2 flex items-center justify-between gap-2">
          <div className="min-w-0">
            <p className="font-mono text-[11px] text-[#8a8f98] leading-tight">OpsDeck</p>
            <p className="text-sm font-semibold text-[#f7f8f8] truncate">{activeMeta.label}</p>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              onClick={onOpenIntegrations}
              aria-label="Integrations and PR Bot settings"
              title="Integrations"
              className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] active:bg-[#1c1c1f]"
            >
              <IconPlug className="size-4" />
            </button>
            <button
              type="button"
              onClick={onOpenPushSettings}
              aria-label="Push notifications"
              title="Push notifications"
              className="relative inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] active:bg-[#1c1c1f]"
            >
              <IconBell className="size-4" />
              {pushSubscribed && (
                <span
                  className="absolute top-2 right-2 size-1.5 rounded-full bg-[#27a644]"
                  aria-hidden="true"
                />
              )}
            </button>
            <button
              type="button"
              onClick={onRefresh}
              aria-label="Refresh telemetry"
              title="Refresh"
              className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] active:bg-[#1c1c1f]"
            >
              <IconRefresh className={`size-4 ${refreshing ? 'animate-spin' : ''}`} />
            </button>
            <button
              type="button"
              onClick={onOpenChangePin}
              aria-label="Change access PIN"
              title="Change PIN"
              className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] active:bg-[#1c1c1f]"
            >
              <IconKey className="size-4" />
            </button>
            <button
              type="button"
              onClick={onLock}
              aria-label="Lock OpsDeck"
              title="Lock session"
              className="inline-flex size-10 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] active:bg-[#1c1c1f]"
            >
              <IconLock className="size-4" />
            </button>
          </div>
        </header>

        <main
          className={
            isAgentView
              ? 'flex-1 min-h-0 w-full max-w-[1160px] mx-auto flex flex-col overflow-hidden px-2.5 sm:px-6 pt-2.5 pb-[calc(4.15rem+env(safe-area-inset-bottom,0px))] md:py-5'
              : 'flex-1 w-full max-w-[1160px] mx-auto px-4 sm:px-6 pt-5 sm:pt-8 app-main'
          }
        >
          {children}
        </main>
      </div>

      {/* Mobile Bottom Navigation */}
      <nav
        aria-label="Mobile navigation"
        className="md:hidden fixed bottom-0 left-0 right-0 z-20 border-t border-[#23252a] bg-[#0f1011]"
        style={{ paddingBottom: 'max(0.35rem, env(safe-area-inset-bottom, 0px))' }}
      >
        <div className={`grid ${visibleNavItems.length === 5 ? 'grid-cols-5' : 'grid-cols-6'} gap-0.5 px-1 pt-1`}>
          {visibleNavItems.map((item) => {
            const active = item.id === activeTab;
            return (
              <button
                key={item.id}
                type="button"
                aria-current={active ? 'page' : undefined}
                onClick={() => onSelectTab(item.id)}
                className={`min-h-[50px] flex flex-col items-center justify-center gap-1 rounded-md px-0.5 text-[10px] leading-tight transition-colors ${
                  active
                    ? 'bg-[#1c1c1f] text-[#f7f8f8] font-medium'
                    : 'text-[#8a8f98] active:bg-[#141516]'
                }`}
              >
                <NavIcon id={item.id} />
                <span className="truncate max-w-full">{item.shortLabel}</span>
              </button>
            );
          })}
        </div>
      </nav>
    </div>
  );
}
