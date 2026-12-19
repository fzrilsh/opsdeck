import type { VoiceCallState } from '../lib/voiceCall';
import { IconClose, IconMic, IconMicOff, IconPhone, IconVolume } from './Icons';

interface VoiceCallOverlayProps {
  open: boolean;
  state: VoiceCallState;
  muted: boolean;
  level: number;
  ttsAvailable: boolean;
  ttsSampleRate: number;
  fallbackSpeech: boolean;
  transcript: string;
  replyDraft: string;
  activeTool: string | null;
  errorMsg: string | null;
  onToggleMute: () => void;
  onInterrupt: () => void;
  onToggleFallbackSpeech: () => void;
  onEndCall: () => void;
}

const STATE_LABELS: Record<VoiceCallState, string> = {
  connecting: 'Connecting...',
  listening: 'Listening',
  transcribing: 'Transcribing...',
  thinking: 'Thinking...',
  speaking: 'Speaking',
  error: 'Error',
};

export function VoiceCallOverlay({
  open,
  state,
  muted,
  level,
  ttsAvailable,
  ttsSampleRate,
  fallbackSpeech,
  transcript,
  replyDraft,
  activeTool,
  errorMsg,
  onToggleMute,
  onInterrupt,
  onToggleFallbackSpeech,
  onEndCall,
}: VoiceCallOverlayProps) {
  if (!open) return null;

  const pct = muted ? 0 : Math.min(100, Math.round(level * 900));
  const dotColor =
    state === 'speaking'
      ? 'bg-[#27a644]'
      : state === 'thinking' || state === 'transcribing'
        ? 'bg-[#5e6ad2]'
        : state === 'error'
          ? 'bg-[#eb5757]'
          : 'bg-[#f7f8f8]';

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby="voice-call-title"
      className="fixed inset-0 z-30 flex items-end sm:items-center justify-center bg-[#08090a]/85 p-3 sm:p-5"
    >
      <div className="w-full max-w-md rounded-xl border border-[#23252a] bg-[#0f1011] p-4 sm:p-5 space-y-4">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <h2 id="voice-call-title" className="text-[15px] font-semibold text-[#f7f8f8]">
                Voice Call
              </h2>
              <span
                className={`inline-flex items-center gap-1.5 rounded border px-2 py-0.5 font-mono text-[11px] ${
                  ttsAvailable
                    ? 'border-[#27a644]/40 bg-[#27a644]/10 text-[#27a644]'
                    : 'border-[#34343a] bg-[#141516] text-[#8a8f98]'
                }`}
              >
                {ttsAvailable
                  ? `Pocket-TTS ${Math.round(ttsSampleRate / 1000)}kHz`
                  : 'TTS Local Offline'}
              </span>
            </div>
            <div className="flex items-center gap-2 text-[12px] text-[#d0d6e0]">
              <span className={`size-2 rounded-full ${dotColor}`} />
              <span>{STATE_LABELS[state]}</span>
              {activeTool && (
                <span className="truncate font-mono text-[11px] text-[#8a8f98]">· {activeTool}</span>
              )}
            </div>
          </div>

          <button
            type="button"
            onClick={onEndCall}
            aria-label="Close voice call"
            className="inline-flex size-10 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98] hover:text-[#f7f8f8]"
          >
            <IconClose className="size-4" />
          </button>
        </div>

        {/* Mic input energy bar */}
        <div className="space-y-1.5">
          <div className="flex items-center justify-between text-[11px] text-[#8a8f98] tabular-nums">
            <span>{muted ? 'Microphone muted' : 'Microphone input'}</span>
            <span className="font-mono">{pct}%</span>
          </div>
          <div className="h-2 w-full overflow-hidden rounded-full border border-[#23252a] bg-[#08090a]">
            <div
              className="h-full bg-[#5e6ad2] transition-[width] duration-75"
              style={{ width: `${pct}%` }}
            />
          </div>
        </div>

        {!ttsAvailable && (
          <label className="flex items-center justify-between gap-3 rounded-lg border border-[#23252a] bg-[#141516] px-3 py-2 text-[12px] text-[#d0d6e0] cursor-pointer">
            <span className="inline-flex items-center gap-2">
              <IconVolume className="size-4 text-[#8a8f98]" />
              <span>Browser speech fallback</span>
            </span>
            <input
              type="checkbox"
              checked={fallbackSpeech}
              onChange={onToggleFallbackSpeech}
              className="size-4 accent-[#5e6ad2]"
            />
          </label>
        )}

        {/* Live transcript & spoken answer preview */}
        <div className="min-h-[96px] max-h-48 overflow-y-auto overscroll-contain rounded-lg border border-[#23252a] bg-[#08090a] p-3 space-y-2 text-[13px] leading-relaxed">
          {transcript ? (
            <div className="text-[#8a8f98]">
              <span className="font-mono text-[10px] uppercase tracking-wider text-[#62666d] mr-1.5">
                You
              </span>
              {transcript}
            </div>
          ) : (
            <div className="text-[12px] text-[#62666d]">
              Speak naturally in Indonesian or English. Pause ~0.7s when finished.
            </div>
          )}
          {replyDraft && (
            <div className="text-[#f7f8f8] border-t border-[#23252a] pt-2">{replyDraft}</div>
          )}
        </div>

        {errorMsg && (
          <div className="rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2 text-[12px] text-[#eb5757]">
            {errorMsg}
          </div>
        )}

        {/* Controls */}
        <div className="flex items-center justify-between gap-2 pt-1">
          <button
            type="button"
            onClick={onToggleMute}
            className={`inline-flex min-h-[48px] flex-1 items-center justify-center gap-2 rounded-lg border px-3 text-[13px] font-medium transition-colors ${
              muted
                ? 'border-[#f0bf00]/40 bg-[#f0bf00]/10 text-[#f0bf00]'
                : 'border-[#23252a] bg-[#141516] text-[#f7f8f8] hover:bg-[#1c1c1f]'
            }`}
          >
            {muted ? <IconMicOff className="size-4" /> : <IconMic className="size-4" />}
            <span>{muted ? 'Unmute' : 'Mute'}</span>
          </button>

          {state === 'speaking' && (
            <button
              type="button"
              onClick={onInterrupt}
              className="inline-flex min-h-[48px] items-center justify-center rounded-lg border border-[#34343a] bg-[#1c1c1f] px-4 text-[13px] font-medium text-[#f7f8f8] hover:bg-[#23252a]"
            >
              Interrupt
            </button>
          )}

          <button
            type="button"
            onClick={onEndCall}
            className="inline-flex min-h-[48px] flex-1 items-center justify-center gap-2 rounded-lg border border-[#eb5757]/40 bg-[#eb5757]/15 px-3 text-[13px] font-medium text-[#eb5757] hover:bg-[#eb5757]/25"
          >
            <IconPhone className="size-4" />
            <span>End Call</span>
          </button>
        </div>
      </div>
    </div>
  );
}
