import { useCallback, useEffect, useRef, useState } from 'react';
import {
  createAgentKey,
  createAgentMemory,
  deleteAgentKey,
  deleteAgentMemory,
  deleteDesktopFlow,
  getAgentSettings,
  listAgentKeys,
  listAgentMemory,
  listAgentTools,
  listDesktopFlows,
  saveAgentSettings,
  testAgentKey,
  toggleAgentKey,
} from '../lib/agentApi';
import { formatRelativeTime } from '../lib/format';
import type {
  AgentMemoryRecord,
  AgentModelSpec,
  AgentProviderKey,
  AgentSettings,
  AgentToolSpec,
  DesktopFlow,
} from '../lib/types';
import { IconCheck, IconClose, IconPlus, IconTrash } from './Icons';

interface AgentSettingsDialogProps {
  open: boolean;
  onClose: () => void;
  onUpdated?: () => void;
}

type SettingsTab = 'keys' | 'pools' | 'memory' | 'flows';

const TIER_ORDER: Array<{ key: string; label: string; help: string }> = [
  { key: 'T2_DEFAULT', label: 'Fast Pool (T2_DEFAULT)', help: 'Default low-latency interactive chat and telemetry tool calls.' },
  { key: 'T3_HEAVY', label: 'Deep Pool (T3_HEAVY)', help: 'Multi-step reasoning, log correlation, and complex planning.' },
  { key: 'T1_UTILITY', label: 'Utility Pool (T1_UTILITY)', help: 'Auto-naming conversation titles and lightweight helpers.' },
  { key: 'EMBEDDING', label: 'Embedding (EMBEDDING)', help: 'Semantic vector indexing for hybrid memory search.' },
  { key: 'STT', label: 'Speech-to-Text (STT)', help: 'Audio transcription pool for Milestone B voice mode.' },
];

export function AgentSettingsDialog({ open, onClose, onUpdated }: AgentSettingsDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [tab, setTab] = useState<SettingsTab>('keys');

  const [keys, setKeys] = useState<AgentProviderKey[]>([]);
  const [newProvider, setNewProvider] = useState<'google' | 'groq'>('google');
  const [newLabel, setNewLabel] = useState('');
  const [newKeyValue, setNewKeyValue] = useState('');
  const [keyBusy, setKeyBusy] = useState(false);
  const [keyNotice, setKeyNotice] = useState<string | null>(null);
  const [keyError, setKeyError] = useState<string | null>(null);
  const [testingId, setTestingId] = useState<string | null>(null);

  const [settings, setSettings] = useState<AgentSettings>({ pools: {}, systemInstructions: '' });
  const [draftModel, setDraftModel] = useState<Record<string, { provider: 'google' | 'groq'; model: string }>>({});
  const [poolBusy, setPoolBusy] = useState(false);
  const [poolNotice, setPoolNotice] = useState<string | null>(null);

  const [memories, setMemories] = useState<AgentMemoryRecord[]>([]);
  const [tools, setTools] = useState<AgentToolSpec[]>([]);
  const [flows, setFlows] = useState<DesktopFlow[]>([]);
  const [deletingFlowId, setDeletingFlowId] = useState<string | null>(null);
  const [memQuery, setMemQuery] = useState('');
  const [memCat, setMemCat] = useState('preference');
  const [memTitle, setMemTitle] = useState('');
  const [memContent, setMemContent] = useState('');
  const [memBusy, setMemBusy] = useState(false);

  const loadAll = useCallback(async () => {
    try {
      const [kList, cfg, mems, toolList, flowList] = await Promise.all([
        listAgentKeys(),
        getAgentSettings(),
        listAgentMemory(''),
        listAgentTools(),
        listDesktopFlows().catch(() => [] as DesktopFlow[]),
      ]);
      setKeys(kList);
      setSettings(cfg);
      setMemories(mems);
      setTools(toolList);
      setFlows(flowList);
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to load agent configuration.');
    }
  }, []);

  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;
    if (open) {
      if (!dlg.open) dlg.showModal();
      void loadAll();
    } else if (dlg.open) {
      dlg.close();
    }
  }, [open, loadAll]);

  // Native <dialog> Esc + light-dismiss fallback for Safari
  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;

    const handleClose = () => {
      dlg.returnValue = '';
      onClose();
    };
    dlg.addEventListener('close', handleClose);

    if ('closedBy' in HTMLDialogElement.prototype) {
      return () => dlg.removeEventListener('close', handleClose);
    }

    let pressedOutside = false;
    const isOutside = (e: PointerEvent) => {
      if (e.target !== dlg) return false;
      const r = dlg.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    const onDown = (e: PointerEvent) => {
      pressedOutside = isOutside(e);
    };
    const onUp = (e: PointerEvent) => {
      if (pressedOutside && isOutside(e)) dlg.close();
    };
    dlg.addEventListener('pointerdown', onDown);
    dlg.addEventListener('pointerup', onUp);
    return () => {
      dlg.removeEventListener('close', handleClose);
      dlg.removeEventListener('pointerdown', onDown);
      dlg.removeEventListener('pointerup', onUp);
    };
  }, [onClose]);

  const handleAddKey = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newKeyValue.trim()) return;
    setKeyBusy(true);
    setKeyError(null);
    setKeyNotice(null);
    try {
      await createAgentKey({
        provider: newProvider,
        label: newLabel.trim() || `${newProvider.toUpperCase()} Key`,
        apiKey: newKeyValue.trim(),
      });
      setNewLabel('');
      setNewKeyValue('');
      setKeyNotice('API key saved securely in encrypted-permission SQLite store.');
      await loadAll();
      onUpdated?.();
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to save API key.');
    } finally {
      setKeyBusy(false);
    }
  };

  const handleToggleKey = async (id: string, nextEnabled: boolean) => {
    try {
      const next = await toggleAgentKey(id, nextEnabled);
      setKeys(next);
      onUpdated?.();
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to update key.');
    }
  };

  const handleDeleteKey = async (id: string) => {
    try {
      await deleteAgentKey(id);
      await loadAll();
      onUpdated?.();
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to delete key.');
    }
  };

  const handleTestKey = async (id: string) => {
    setTestingId(id);
    setKeyError(null);
    setKeyNotice(null);
    try {
      const res = await testAgentKey(id);
      if (res.ok) {
        setKeyNotice(res.message || 'API key verified.');
      } else {
        setKeyError(res.error || 'Key verification failed.');
      }
      await loadAll();
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Key test failed.');
    } finally {
      setTestingId(null);
    }
  };

  const handleAddModelToTier = (tierKey: string) => {
    const draft = draftModel[tierKey] ?? { provider: 'google', model: '' };
    const modelName = draft.model.trim();
    if (!modelName) return;
    const current = settings.pools[tierKey] ?? [];
    setSettings((prev) => ({
      ...prev,
      pools: {
        ...prev.pools,
        [tierKey]: [...current, { provider: draft.provider, model: modelName }],
      },
    }));
    setDraftModel((prev) => ({ ...prev, [tierKey]: { ...draft, model: '' } }));
  };

  const handleMoveModel = (tierKey: string, idx: number, dir: -1 | 1) => {
    const list = [...(settings.pools[tierKey] ?? [])];
    const target = idx + dir;
    if (target < 0 || target >= list.length) return;
    [list[idx], list[target]] = [list[target], list[idx]];
    setSettings((prev) => ({
      ...prev,
      pools: { ...prev.pools, [tierKey]: list },
    }));
  };

  const handleRemoveModel = (tierKey: string, idx: number) => {
    const list = [...(settings.pools[tierKey] ?? [])];
    if (list.length <= 1) return;
    list.splice(idx, 1);
    setSettings((prev) => ({
      ...prev,
      pools: { ...prev.pools, [tierKey]: list },
    }));
  };

  const handleSavePools = async () => {
    setPoolBusy(true);
    setPoolNotice(null);
    try {
      const saved = await saveAgentSettings(settings);
      setSettings(saved);
      setPoolNotice('Model pools and system instructions updated.');
      onUpdated?.();
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to save pools.');
    } finally {
      setPoolBusy(false);
    }
  };

  const handleSearchMemories = async () => {
    try {
      const mems = await listAgentMemory(memQuery);
      setMemories(mems);
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to query memory.');
    }
  };

  const handleCreateMemory = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!memTitle.trim() || !memContent.trim()) return;
    setMemBusy(true);
    try {
      await createAgentMemory({ category: memCat, title: memTitle.trim(), content: memContent.trim() });
      setMemTitle('');
      setMemContent('');
      const mems = await listAgentMemory(memQuery);
      setMemories(mems);
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to save memory.');
    } finally {
      setMemBusy(false);
    }
  };

  const handleDeleteMemory = async (id: number) => {
    try {
      await deleteAgentMemory(id);
      setMemories((prev) => prev.filter((m) => m.id !== id));
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to delete memory.');
    }
  };

  const handleDeleteFlow = async (id: string) => {
    setDeletingFlowId(id);
    setKeyError(null);
    try {
      await deleteDesktopFlow(id);
      setFlows((prev) => prev.filter((f) => f.id !== id));
    } catch (err) {
      setKeyError(err instanceof Error ? err.message : 'Failed to delete flow.');
    } finally {
      setDeletingFlowId(null);
    }
  };

  return (
    <dialog
      ref={dialogRef}
      {...({ closedby: 'any' } as Record<string, string>)}
      aria-labelledby="agent-settings-title"
      className="ops-dialog-wide"
    >
      <div className="flex flex-col max-h-[86dvh] overflow-hidden">
      <div className="flex items-start justify-between gap-3 border-b border-[#23252a] px-4 sm:px-5 py-3.5 shrink-0">
        <div className="min-w-0">
          <h1 id="agent-settings-title" className="text-[15px] font-semibold tracking-[-0.01em] text-[#f7f8f8]">
            Agent Configuration
          </h1>
          <p className="text-[12px] text-[#8a8f98] mt-0.5">
            Manage Google AI Studio / Groq keys, model fallback pools, memory, and tools.
          </p>
        </div>
        <button
          type="button"
          onClick={() => dialogRef.current?.close()}
          aria-label="Close agent settings"
          className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:text-[#f7f8f8] hover:bg-[#1c1c1f]"
        >
          <IconClose className="size-4" />
        </button>
      </div>

      {/* Subtabs */}
      <div className="flex gap-1 border-b border-[#23252a] bg-[#08090a] px-3 sm:px-5 py-2 shrink-0 overflow-x-auto">
        {(
          [
            ['keys', `Keys (${keys.filter((k) => k.enabled).length})`],
            ['pools', 'Models'],
            ['memory', `Memory (${memories.length}) & Tools (${tools.length})`],
            ['flows', `Flows (${flows.length})`],
          ] as Array<[SettingsTab, string]>
        ).map(([id, label]) => (
          <button
            key={id}
            type="button"
            onClick={() => setTab(id)}
            className={`min-h-[34px] shrink-0 rounded-md px-2.5 sm:px-3 text-[12px] font-medium transition-colors ${
              tab === id
                ? 'bg-[#1c1c1f] text-[#f7f8f8] border border-[#34343a]'
                : 'text-[#8a8f98] hover:text-[#d0d6e0] border border-transparent'
            }`}
          >
            {label}
          </button>
        ))}
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain p-4 sm:p-5 space-y-5">
        {keyError && (
          <div className="rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/10 px-3.5 py-2.5 text-[12px] text-[#eb5757]">
            {keyError}
          </div>
        )}
        {keyNotice && (
          <div className="rounded-lg border border-[#27a644]/40 bg-[#27a644]/10 px-3.5 py-2.5 text-[12px] text-[#27a644]">
            {keyNotice}
          </div>
        )}
        {poolNotice && (
          <div className="rounded-lg border border-[#27a644]/40 bg-[#27a644]/10 px-3.5 py-2.5 text-[12px] text-[#27a644]">
            {poolNotice}
          </div>
        )}

        {tab === 'keys' && (
          <div className="space-y-5">
            <form onSubmit={handleAddKey} className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 sm:p-4 space-y-3">
              <div className="text-[13px] font-medium text-[#f7f8f8]">Add Provider Key</div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                <label className="block">
                  <span className="text-[11px] text-[#8a8f98]">Provider</span>
                  <select
                    value={newProvider}
                    onChange={(e) => setNewProvider(e.target.value as 'google' | 'groq')}
                    className="mt-1 w-full h-10 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[13px] text-[#f7f8f8]"
                  >
                    <option value="google">Google AI Studio</option>
                    <option value="groq">Groq Cloud</option>
                  </select>
                </label>
                <label className="block">
                  <span className="text-[11px] text-[#8a8f98]">Label</span>
                  <input
                    type="text"
                    value={newLabel}
                    onChange={(e) => setNewLabel(e.target.value)}
                    placeholder="Personal Gemini Key"
                    className="mt-1 w-full h-10 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[13px] text-[#f7f8f8] placeholder:text-[#62666d]"
                  />
                </label>
                <label className="block">
                  <span className="text-[11px] text-[#8a8f98]">API Key</span>
                  <input
                    type="password"
                    value={newKeyValue}
                    onChange={(e) => setNewKeyValue(e.target.value)}
                    placeholder={newProvider === 'google' ? 'AIza...' : 'gsk_...'}
                    required
                    className="mt-1 w-full h-10 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[13px] font-mono text-[#f7f8f8] placeholder:text-[#62666d]"
                  />
                </label>
              </div>
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5 pt-1">
                <span className="text-[11px] text-[#8a8f98]">
                  Keys rotate automatically on 429 rate limits per (key, model) pair.
                </span>
                <button
                  type="submit"
                  disabled={keyBusy || !newKeyValue.trim()}
                  className="inline-flex min-h-[38px] items-center justify-center gap-1.5 rounded-md bg-[#e5e5e6] px-3.5 text-[12px] font-medium text-[#08090a] hover:bg-white disabled:opacity-50 shrink-0"
                >
                  <IconPlus className="size-3.5" />
                  <span>{keyBusy ? 'Saving...' : 'Add Key'}</span>
                </button>
              </div>
            </form>

            <div className="space-y-2">
              <div className="text-[12px] font-medium uppercase tracking-wider text-[#8a8f98]">
                Saved Keys ({keys.length})
              </div>
              {keys.length === 0 ? (
                <div className="rounded-lg border border-dashed border-[#23252a] p-4 text-[13px] text-[#8a8f98]">
                  No keys added yet. Add at least one Google AI Studio or Groq API key above.
                </div>
              ) : (
                keys.map((k) => (
                  <div
                    key={k.id}
                    className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 rounded-lg border border-[#23252a] bg-[#141516] px-3.5 py-3"
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="rounded px-1.5 py-0.5 text-[10px] font-medium uppercase bg-[#1c1c1f] border border-[#34343a] text-[#d0d6e0]">
                          {k.provider}
                        </span>
                        <span className="text-[13px] font-medium text-[#f7f8f8] truncate">{k.label}</span>
                        <code className="text-[11px] font-mono text-[#8a8f98]">{k.maskedKey}</code>
                      </div>
                      {k.lastError && (
                        <p className="text-[11px] text-[#f0bf00] mt-1 break-all">Last error: {k.lastError}</p>
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-2 shrink-0">
                      <button
                        type="button"
                        onClick={() => void handleTestKey(k.id)}
                        disabled={testingId === k.id}
                        className="min-h-[34px] rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 text-[12px] text-[#d0d6e0] hover:bg-[#1c1c1f]"
                      >
                        {testingId === k.id ? 'Testing...' : 'Test'}
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleToggleKey(k.id, !k.enabled)}
                        className={`min-h-[34px] rounded-md border px-2.5 text-[12px] font-medium ${
                          k.enabled
                            ? 'border-[#27a644]/40 bg-[#27a644]/10 text-[#27a644]'
                            : 'border-[#23252a] bg-[#0f1011] text-[#8a8f98]'
                        }`}
                      >
                        {k.enabled ? 'Enabled' : 'Disabled'}
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleDeleteKey(k.id)}
                        aria-label={`Delete key ${k.label}`}
                        className="inline-flex size-9 items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#eb5757] hover:border-[#eb5757]/40"
                      >
                        <IconTrash className="size-3.5" />
                      </button>
                    </div>
                  </div>
                ))
              )}
            </div>
          </div>
        )}

        {tab === 'pools' && (
          <div className="space-y-4">
            {TIER_ORDER.map((tier) => {
              const items: AgentModelSpec[] = settings.pools[tier.key] ?? [];
              const draft = draftModel[tier.key] ?? { provider: 'google', model: '' };
              return (
                <div key={tier.key} className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 space-y-2.5">
                  <div>
                    <div className="text-[13px] font-medium text-[#f7f8f8]">{tier.label}</div>
                    <div className="text-[11px] text-[#8a8f98]">{tier.help}</div>
                  </div>
                  <div className="space-y-1.5">
                    {items.map((spec, idx) => (
                      <div
                        key={`${spec.provider}-${spec.model}-${idx}`}
                        className="flex items-center justify-between gap-2 rounded-md border border-[#23252a] bg-[#0f1011] px-2.5 py-1.5 text-[12px]"
                      >
                        <div className="flex items-center gap-2 min-w-0">
                          <span className="tabular-nums text-[11px] text-[#62666d] w-4">{idx + 1}.</span>
                          <span className="rounded px-1.5 py-0.5 text-[10px] uppercase bg-[#1c1c1f] text-[#8a8f98]">
                            {spec.provider}
                          </span>
                          <code className="font-mono text-[#f7f8f8] truncate">{spec.model}</code>
                        </div>
                        <div className="flex items-center gap-1 shrink-0">
                          <button
                            type="button"
                            onClick={() => handleMoveModel(tier.key, idx, -1)}
                            disabled={idx === 0}
                            className="px-2 py-1 text-[11px] text-[#8a8f98] hover:text-[#f7f8f8] disabled:opacity-30"
                          >
                            Up
                          </button>
                          <button
                            type="button"
                            onClick={() => handleMoveModel(tier.key, idx, 1)}
                            disabled={idx === items.length - 1}
                            className="px-2 py-1 text-[11px] text-[#8a8f98] hover:text-[#f7f8f8] disabled:opacity-30"
                          >
                            Down
                          </button>
                          <button
                            type="button"
                            onClick={() => handleRemoveModel(tier.key, idx)}
                            disabled={items.length <= 1}
                            aria-label={`Remove ${spec.model}`}
                            className="p-1 text-[#8a8f98] hover:text-[#eb5757] disabled:opacity-30"
                          >
                            <IconClose className="size-3.5" />
                          </button>
                        </div>
                      </div>
                    ))}
                  </div>
                  <div className="flex flex-col sm:flex-row gap-2 pt-1">
                    <select
                      value={draft.provider}
                      onChange={(e) =>
                        setDraftModel((prev) => ({
                          ...prev,
                          [tier.key]: { provider: e.target.value as 'google' | 'groq', model: draft.model },
                        }))
                      }
                      className="h-9 rounded-md border border-[#23252a] bg-[#08090a] px-2 text-[12px] text-[#f7f8f8]"
                    >
                      <option value="google">google</option>
                      <option value="groq">groq</option>
                    </select>
                    <input
                      type="text"
                      value={draft.model}
                      onChange={(e) =>
                        setDraftModel((prev) => ({
                          ...prev,
                          [tier.key]: { provider: draft.provider, model: e.target.value },
                        }))
                      }
                      placeholder="Add model ID (e.g. gemini-2.5-flash)"
                      className="flex-1 h-9 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[12px] font-mono text-[#f7f8f8]"
                    />
                    <button
                      type="button"
                      onClick={() => handleAddModelToTier(tier.key)}
                      className="h-9 rounded-md border border-[#34343a] bg-[#1c1c1f] px-3 text-[12px] text-[#f7f8f8] hover:bg-[#23252a]"
                    >
                      Add
                    </button>
                  </div>
                </div>
              );
            })}

            <div className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 space-y-2">
              <label htmlFor="custom-sys-instructions" className="block text-[13px] font-medium text-[#f7f8f8]">
                Custom System Instructions
              </label>
              <textarea
                id="custom-sys-instructions"
                rows={3}
                value={settings.systemInstructions}
                onChange={(e) => setSettings((prev) => ({ ...prev, systemInstructions: e.target.value }))}
                placeholder="Optional extra instructions appended to every turn (e.g. 'Always answer in Bahasa Indonesia and keep Docker logs brief')."
                className="w-full rounded-md border border-[#23252a] bg-[#08090a] p-2.5 text-[12px] text-[#f7f8f8] placeholder:text-[#62666d]"
              />
            </div>

            <div className="flex justify-end">
              <button
                type="button"
                onClick={() => void handleSavePools()}
                disabled={poolBusy}
                className="inline-flex min-h-[38px] items-center gap-1.5 rounded-md bg-[#e5e5e6] px-4 text-[12px] font-medium text-[#08090a] hover:bg-white disabled:opacity-50"
              >
                <IconCheck className="size-3.5" />
                <span>{poolBusy ? 'Saving...' : 'Save Model Pools'}</span>
              </button>
            </div>
          </div>
        )}

        {tab === 'memory' && (
          <div className="space-y-5">
            <form onSubmit={handleCreateMemory} className="rounded-lg border border-[#23252a] bg-[#141516] p-3.5 space-y-2.5">
              <div className="text-[13px] font-medium text-[#f7f8f8]">Add Persistent Memory</div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                <select
                  value={memCat}
                  onChange={(e) => setMemCat(e.target.value)}
                  className="h-9 rounded-md border border-[#23252a] bg-[#08090a] px-2 text-[12px] text-[#f7f8f8]"
                >
                  <option value="preference">preference</option>
                  <option value="architecture">architecture</option>
                  <option value="runbook">runbook</option>
                  <option value="note">note</option>
                </select>
                <input
                  type="text"
                  value={memTitle}
                  onChange={(e) => setMemTitle(e.target.value)}
                  placeholder="Title (e.g. Deploy flow)"
                  className="sm:col-span-2 h-9 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[12px] text-[#f7f8f8]"
                />
              </div>
              <textarea
                rows={2}
                value={memContent}
                onChange={(e) => setMemContent(e.target.value)}
                placeholder="Content remembered across sessions..."
                className="w-full rounded-md border border-[#23252a] bg-[#08090a] p-2.5 text-[12px] text-[#f7f8f8]"
              />
              <div className="flex justify-end">
                <button
                  type="submit"
                  disabled={memBusy || !memTitle.trim() || !memContent.trim()}
                  className="min-h-[36px] rounded-md bg-[#e5e5e6] px-3 text-[12px] font-medium text-[#08090a] hover:bg-white disabled:opacity-50"
                >
                  {memBusy ? 'Saving...' : 'Save Memory'}
                </button>
              </div>
            </form>

            <div className="space-y-2">
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2">
                <div className="text-[12px] font-medium uppercase tracking-wider text-[#8a8f98]">
                  Stored Memories ({memories.length})
                </div>
                <div className="flex gap-1.5">
                  <input
                    type="search"
                    value={memQuery}
                    onChange={(e) => setMemQuery(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault();
                        void handleSearchMemories();
                      }
                    }}
                    placeholder="Hybrid search..."
                    className="h-8 rounded-md border border-[#23252a] bg-[#08090a] px-2.5 text-[12px] text-[#f7f8f8]"
                  />
                  <button
                    type="button"
                    onClick={() => void handleSearchMemories()}
                    className="h-8 rounded-md border border-[#23252a] bg-[#141516] px-2.5 text-[12px] text-[#d0d6e0]"
                  >
                    Search
                  </button>
                </div>
              </div>
              {memories.length === 0 ? (
                <div className="rounded-lg border border-dashed border-[#23252a] p-3 text-[12px] text-[#8a8f98]">
                  No memories recorded yet.
                </div>
              ) : (
                memories.map((m) => (
                  <div
                    key={m.id}
                    className="flex items-start justify-between gap-3 rounded-lg border border-[#23252a] bg-[#141516] p-3"
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="rounded px-1.5 py-0.5 text-[10px] uppercase bg-[#1c1c1f] text-[#8a8f98]">
                          {m.category}
                        </span>
                        <span className="text-[13px] font-medium text-[#f7f8f8]">{m.title}</span>
                        {m.hasVector && (
                          <span className="text-[10px] text-[#27a644]">vector</span>
                        )}
                      </div>
                      <p className="text-[12px] text-[#d0d6e0] mt-1 whitespace-pre-wrap">{m.content}</p>
                    </div>
                    <button
                      type="button"
                      onClick={() => void handleDeleteMemory(m.id)}
                      aria-label={`Delete memory ${m.title}`}
                      className="p-1.5 text-[#8a8f98] hover:text-[#eb5757]"
                    >
                      <IconTrash className="size-3.5" />
                    </button>
                  </div>
                ))
              )}
            </div>

            <div className="space-y-2 pt-2 border-t border-[#23252a]">
              <div className="text-[12px] font-medium uppercase tracking-wider text-[#8a8f98]">
                Active Tool Registry ({tools.length})
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                {tools.map((t) => (
                  <div key={t.name} className="rounded-lg border border-[#23252a] bg-[#141516] p-2.5">
                    <div className="flex items-center justify-between gap-2">
                      <code className="text-[12px] font-mono text-[#f7f8f8] truncate">{t.name}</code>
                      <div className="flex items-center gap-1 shrink-0">
                        <span className="rounded px-1.5 py-0.5 text-[10px] bg-[#1c1c1f] text-[#8a8f98]">
                          {t.source}
                        </span>
                        {t.requiresConfirmation && (
                          <span className="rounded px-1.5 py-0.5 text-[10px] bg-[#f0bf00]/15 text-[#f0bf00]">
                            confirm
                          </span>
                        )}
                      </div>
                    </div>
                    <p className="text-[11px] text-[#8a8f98] mt-1">{t.description}</p>
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}

        {tab === 'flows' && (
          <div className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-[12px] font-medium uppercase tracking-wider text-[#8a8f98]">
                  Saved Desktop Flows ({flows.length})
                </div>
                <p className="text-[11px] text-[#8a8f98] mt-0.5">
                  Parameterized multi-step macOS workflows auto-saved after successful desktop tasks.
                </p>
              </div>
            </div>

            {flows.length === 0 ? (
              <div className="rounded-lg border border-dashed border-[#23252a] p-4 text-[12px] text-[#8a8f98]">
                No saved desktop flows yet. Complete a multi-step desktop action (2+ steps) and the agent will save a reusable flow automatically.
              </div>
            ) : (
              <div className="space-y-2.5">
                {flows.map((flow) => (
                  <div
                    key={flow.id}
                    className="flex items-start justify-between gap-3 rounded-lg border border-[#23252a] bg-[#141516] p-3.5"
                  >
                    <div className="min-w-0 space-y-1.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[13px] font-medium text-[#f7f8f8]">{flow.name}</span>
                        {flow.appName && (
                          <span className="rounded border border-[#34343a] bg-[#1c1c1f] px-1.5 py-0.5 text-[10px] font-medium text-[#d0d6e0]">
                            {flow.appName}
                          </span>
                        )}
                        <span className="rounded bg-[#0f1011] border border-[#23252a] px-1.5 py-0.5 font-mono text-[10px] text-[#8a8f98] tabular-nums">
                          {flow.stepCount} {flow.stepCount === 1 ? 'step' : 'steps'}
                        </span>
                      </div>

                      {flow.description && (
                        <p className="text-[12px] text-[#d0d6e0] leading-relaxed">{flow.description}</p>
                      )}

                      {flow.params && flow.params.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                          <span className="text-[10px] uppercase tracking-wider text-[#8a8f98]">Params:</span>
                          {flow.params.map((param) => (
                            <code
                              key={param}
                              className="rounded border border-[#5e6ad2]/40 bg-[#5e6ad2]/10 px-1.5 py-0.5 font-mono text-[10px] text-[#d0d6e0]"
                            >
                              {`{{${param}}}`}
                            </code>
                          ))}
                        </div>
                      )}

                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] text-[#8a8f98] tabular-nums pt-0.5">
                        <span className="text-[#27a644]">{flow.successCount} ok</span>
                        <span className={flow.failCount > 0 ? 'text-[#eb5757]' : 'text-[#8a8f98]'}>
                          {flow.failCount} fail
                        </span>
                        <span>
                          Last used: {flow.lastUsedAt ? formatRelativeTime(flow.lastUsedAt) : 'never'}
                        </span>
                      </div>
                    </div>

                    <button
                      type="button"
                      disabled={deletingFlowId === flow.id}
                      onClick={() => void handleDeleteFlow(flow.id)}
                      aria-label={`Delete flow ${flow.name}`}
                      title={`Delete flow ${flow.name}`}
                      className="inline-flex size-9 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#0f1011] text-[#8a8f98] hover:text-[#eb5757] hover:border-[#eb5757]/40 disabled:opacity-40"
                    >
                      <IconTrash className="size-3.5" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </div>
      </div>
    </dialog>
  );
}
