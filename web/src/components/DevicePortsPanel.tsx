import { useState } from 'react';
import { buildServiceUrl } from '../lib/format';
import type { PortEntry } from '../lib/types';
import { IconCheck, IconCopy, IconExternalLink } from './Icons';
import { EmptyNotice } from './StateNotice';
import { StatusBadge } from './StatusBadge';

interface DevicePortsPanelProps {
  ports: PortEntry[];
  hostAddress: string | null;
  caption: string;
  subtitle: string;
  networkMeta?: string[];
}

export function DevicePortsPanel({
  ports,
  hostAddress,
  caption,
  subtitle,
  networkMeta = [],
}: DevicePortsPanelProps) {
  const [copiedPort, setCopiedPort] = useState<number | null>(null);

  function copyTargetFor(entry: PortEntry): string {
    if (entry.openableHttp) {
      return buildServiceUrl(entry.port, entry.path, hostAddress);
    }
    const host =
      entry.bindAddress && entry.bindAddress !== '0.0.0.0'
        ? entry.bindAddress
        : hostAddress || '127.0.0.1';
    return `${host}:${entry.port}`;
  }

  async function handleCopy(entry: PortEntry) {
    const text = copyTargetFor(entry);
    try {
      await navigator.clipboard.writeText(text);
      setCopiedPort(entry.port);
      setTimeout(() => setCopiedPort(null), 1600);
    } catch {
      // Clipboard blocked in non-HTTPS contexts
    }
  }

  if (ports.length === 0) {
    return (
      <EmptyNotice
        title="No listening ports reported"
        description="Published container ports and native daemon ports for this device will appear here once detected."
      />
    );
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <p className="text-xs text-[#8a8f98]">{subtitle}</p>
        {networkMeta.length > 0 && (
          <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-[#8a8f98]">
            {networkMeta.map((item) => (
              <span key={item}>{item}</span>
            ))}
          </div>
        )}
      </div>

      <div
        tabIndex={0}
        role="region"
        aria-label={caption}
        className="ops-table-wrap surface-card overflow-hidden"
      >
        <table className="ops-table text-sm">
          <caption className="sr-only">{caption}</caption>
          <thead>
            <tr className="text-left">
              <th>Port</th>
              <th>Project</th>
              <th>Service</th>
              <th>Startup</th>
              <th>Status</th>
              <th className="text-right">Actions</th>
            </tr>
          </thead>
          <tbody>
            {ports.map((entry) => {
              const copyText = copyTargetFor(entry);
              const openUrl = entry.openableHttp
                ? buildServiceUrl(entry.port, entry.path, hostAddress)
                : '';
              const isRunning = entry.status === 'running';
              const autoLabel =
                entry.autoStart === 'native'
                  ? 'native'
                  : entry.autoStart === 'yes'
                    ? 'auto'
                    : 'manual';
              return (
                <tr key={entry.port}>
                  <th scope="row" className="whitespace-nowrap">
                    <div className="flex items-baseline gap-2">
                      <span className="font-mono text-sm font-semibold text-[#f7f8f8] tabular-nums">
                        :{entry.port}
                      </span>
                      <span className="font-mono text-[11px] font-normal text-[#8a8f98]">
                        {entry.bindAddress}
                      </span>
                    </div>
                  </th>
                  <td data-label="Project" className="text-sm font-medium text-[#d0d6e0] whitespace-nowrap">
                    <div>{entry.project}</div>
                  </td>
                  <td data-label="Service">
                    <div>
                      <p className="text-sm font-medium text-[#f7f8f8] leading-snug">{entry.service}</p>
                      <p className="text-xs text-[#8a8f98] mt-0.5 leading-snug">{entry.note}</p>
                    </div>
                  </td>
                  <td data-label="Startup" className="whitespace-nowrap">
                    <div>
                      <span className="inline-block rounded border border-[#23252a] bg-[#141516] px-2 py-0.5 font-mono text-xs text-[#d0d6e0]">
                        {autoLabel}
                      </span>
                    </div>
                  </td>
                  <td data-label="Status" className="whitespace-nowrap">
                    <div>
                      <StatusBadge
                        label={isRunning ? 'Running' : entry.status === 'stopped' ? 'Stopped' : 'Unknown'}
                        tone={isRunning ? 'green' : 'neutral'}
                      />
                    </div>
                  </td>
                  <td data-label="Actions" className="sm:text-right whitespace-nowrap">
                    <div className="inline-flex items-center gap-2">
                      {entry.openableHttp ? (
                        <a
                          href={openUrl}
                          target="_blank"
                          rel="noreferrer"
                          aria-label={`Open ${entry.service} on port ${entry.port}`}
                          title={`Open :${entry.port}`}
                          className={`inline-flex size-10 sm:size-9 items-center justify-center rounded-md border transition-colors ${
                            isRunning
                              ? 'border-[#23252a] bg-[#141516] text-[#4ea7fc] hover:bg-[#1c1c1f]'
                              : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#d0d6e0] hover:bg-[#141516]'
                          }`}
                        >
                          <IconExternalLink className="size-4" />
                        </a>
                      ) : (
                        <span className="font-mono text-xs text-[#8a8f98] px-1">
                          {entry.protocol.toUpperCase()}
                        </span>
                      )}
                      <button
                        type="button"
                        onClick={() => void handleCopy(entry)}
                        aria-label={`Copy address for port ${entry.port}`}
                        title={copiedPort === entry.port ? 'Copied' : `Copy ${copyText}`}
                        className="inline-flex size-10 sm:size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#d0d6e0] hover:bg-[#1c1c1f] hover:text-[#f7f8f8]"
                      >
                        {copiedPort === entry.port ? (
                          <IconCheck className="size-4 text-[#27a644]" />
                        ) : (
                          <IconCopy className="size-4" />
                        )}
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}
