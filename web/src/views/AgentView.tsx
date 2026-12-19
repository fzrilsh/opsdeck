import { memo } from 'react';
import { AgentChatPanel } from '../components/AgentChatPanel';

interface AgentViewProps {
  initialSessionId?: string | null;
  macOnline?: boolean;
  macStatusLoaded?: boolean;
  macLastSeenAt?: string | null;
  activeDeviceId?: string;
  onSessionChange?: (sessionId: string) => void;
  onRefreshStatus?: () => void;
  onOpenDevices?: () => void;
}

function areAgentViewPropsEqual(prev: AgentViewProps, next: AgentViewProps): boolean {
  if (prev.initialSessionId !== next.initialSessionId) return false;
  if (prev.activeDeviceId !== next.activeDeviceId) return false;
  if (Boolean(prev.onRefreshStatus) !== Boolean(next.onRefreshStatus)) return false;
  if (Boolean(prev.onOpenDevices) !== Boolean(next.onOpenDevices)) return false;
  return true;
}

function AgentViewInner({
  initialSessionId,
  activeDeviceId,
  onSessionChange,
  onRefreshStatus,
  onOpenDevices,
}: AgentViewProps) {
  return (
    <AgentChatPanel
      variant="full"
      initialSessionId={initialSessionId}
      activeDeviceId={activeDeviceId}
      onSessionChange={onSessionChange}
      onRefreshStatus={onRefreshStatus}
      onOpenDevices={onOpenDevices}
    />
  );
}

export const AgentView = memo(AgentViewInner, areAgentViewPropsEqual);
