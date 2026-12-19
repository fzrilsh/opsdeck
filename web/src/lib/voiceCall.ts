import type {
  AgentConfirmationRequest,
  AgentMediaAttachment,
  AgentMessage,
  AgentToolCall,
} from './types';

export type VoiceCallState =
  | 'connecting'
  | 'listening'
  | 'transcribing'
  | 'thinking'
  | 'speaking'
  | 'error';

export interface VoiceCallCallbacks {
  onStateChange?: (state: VoiceCallState) => void;
  onReady?: (info: { ttsAvailable: boolean; ttsSampleRate: number }) => void;
  onSession?: (sessionId: string) => void;
  onLevel?: (rms: number) => void;
  onTranscript?: (text: string) => void;
  onUserSaved?: (msg: AgentMessage) => void;
  onToken?: (delta: string) => void;
  onToolStart?: (ev: AgentToolCall) => void;
  onConfirmationRequired?: (req: AgentConfirmationRequest) => void;
  onToolDone?: (ev: { id: string; name: string; status: string; result?: string }) => void;
  onMediaAttached?: (att: AgentMediaAttachment) => void;
  onDone?: (msg: AgentMessage) => void;
  onError?: (msg: string) => void;
  onClose?: () => void;
}

const TARGET_INPUT_RATE = 16000;
const CHUNK_MS = 32; // 512 samples @ 16kHz
const PREROLL_CHUNKS = 15; // ~480ms pre-speech buffer
const SPEECH_RMS_THRESHOLD = 0.012;
const SILENCE_RMS_THRESHOLD = 0.008;
const BARGE_IN_RMS_THRESHOLD = 0.032;
const BARGE_IN_HOLD_CHUNKS = 6; // ~192ms
const SILENCE_END_CHUNKS = Math.ceil(900 / CHUNK_MS); // ~900ms
const MIN_UTTERANCE_CHUNKS = Math.ceil(300 / CHUNK_MS); // ~300ms
const MAX_UTTERANCE_CHUNKS = Math.ceil(25000 / CHUNK_MS); // 25s cap

function encodeWavPCM16(chunks: Int16Array[], rate = TARGET_INPUT_RATE): ArrayBuffer {
  let totalSamples = 0;
  for (const c of chunks) totalSamples += c.length;
  const dataBytes = totalSamples * 2;
  const buf = new ArrayBuffer(44 + dataBytes);
  const view = new DataView(buf);

  const writeStr = (offset: number, s: string) => {
    for (let i = 0; i < s.length; i++) {
      view.setUint8(offset + i, s.charCodeAt(i));
    }
  };

  writeStr(0, 'RIFF');
  view.setUint32(4, 36 + dataBytes, true);
  writeStr(8, 'WAVEfmt ');
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true);
  view.setUint16(22, 1, true);
  view.setUint32(24, rate, true);
  view.setUint32(28, rate * 2, true);
  view.setUint16(32, 2, true);
  view.setUint16(34, 16, true);
  writeStr(36, 'data');
  view.setUint32(40, dataBytes, true);

  let offset = 44;
  for (const c of chunks) {
    for (let i = 0; i < c.length; i++) {
      view.setInt16(offset, c[i], true);
      offset += 2;
    }
  }
  return buf;
}

export class VoiceCallClient {
  private cb: VoiceCallCallbacks;
  private ws: WebSocket | null = null;
  private audioCtx: AudioContext | null = null;
  private micStream: MediaStream | null = null;
  private micSource: MediaStreamAudioSourceNode | null = null;
  private micNode: AudioWorkletNode | null = null;
  private playerNode: AudioWorkletNode | null = null;
  private muteGain: GainNode | null = null;

  private state: VoiceCallState = 'connecting';
  private muted = false;
  private stopped = false;
  private ttsAvailable = false;
  private ttsSampleRate = 24000;
  private fallbackSpeech = false;
  private activeStreamId = '';

  // Client VAD state
  private preRoll: Int16Array[] = [];
  private speechChunks: Int16Array[] = [];
  private speechDetected = false;
  private speechStartConfirm = 0;
  private silentCount = 0;
  private bargeInHold = 0;
  private speechChunksCounter = 0;

  constructor(callbacks: VoiceCallCallbacks) {
    this.cb = callbacks;
  }

  setMuted(next: boolean) {
    this.muted = next;
    if (this.micStream) {
      for (const track of this.micStream.getAudioTracks()) {
        track.enabled = !next;
      }
    }
    if (next) {
      this.resetVAD();
      this.cb.onLevel?.(0);
    }
  }

  setFallbackSpeech(enabled: boolean) {
    this.fallbackSpeech = enabled;
    if (!enabled && typeof window !== 'undefined' && 'speechSynthesis' in window) {
      window.speechSynthesis.cancel();
    }
  }

  triggerBargeIn() {
    this.interruptPlayback();
    this.resetVAD();
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify({ type: 'barge_in' }));
    }
    this.setState('listening');
  }

  async start(sessionId: string, tier: 'fast' | 'deep') {
    this.stopped = false;
    this.setState('connecting');

    if (typeof window === 'undefined' || !navigator.mediaDevices?.getUserMedia) {
      throw new Error('Microphone access is unavailable in this browser context.');
    }

    // Unlock AudioContext synchronously during user click gesture at native hardware rate.
    const AudioCtx =
      window.AudioContext ||
      (window as unknown as { webkitAudioContext: typeof AudioContext }).webkitAudioContext;
    this.audioCtx = new AudioCtx();
    if (this.audioCtx.state === 'suspended') {
      await this.audioCtx.resume();
    }

    this.micStream = await navigator.mediaDevices.getUserMedia({
      audio: {
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
    });
    if (this.stopped) {
      this.stop();
      return;
    }

    await Promise.all([
      this.audioCtx.audioWorklet.addModule('/pcm-player-worklet.js?v=2'),
      this.audioCtx.audioWorklet.addModule('/mic-capture-worklet.js?v=2'),
    ]);
    if (this.stopped) {
      this.stop();
      return;
    }

    this.playerNode = new AudioWorkletNode(this.audioCtx, 'pcm-player-processor', {
      outputChannelCount: [1],
    });
    this.playerNode.connect(this.audioCtx.destination);
    this.playerNode.port.onmessage = (ev) => {
      if (ev.data?.type === 'drained' && this.state === 'speaking') {
        this.activeStreamId = '';
        this.resetVAD();
        this.setState('listening');
      }
    };

    this.micNode = new AudioWorkletNode(this.audioCtx, 'mic-capture-processor');
    this.micSource = this.audioCtx.createMediaStreamSource(this.micStream);
    this.muteGain = this.audioCtx.createGain();
    this.muteGain.gain.value = 0;

    this.micSource.connect(this.micNode);
    this.micNode.connect(this.muteGain);
    this.muteGain.connect(this.audioCtx.destination);

    this.micNode.port.onmessage = (ev) => {
      const data = ev.data as { type?: string; pcm16?: ArrayBuffer; rms?: number };
      if (data?.type !== 'chunk' || !data.pcm16) return;
      this.handleMicChunk(new Int16Array(data.pcm16), data.rms ?? 0);
    };

    const wsProto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${wsProto}//${window.location.host}/ws/agent/voice`;
    const ws = new WebSocket(wsURL);
    ws.binaryType = 'arraybuffer';
    this.ws = ws;

    ws.onopen = () => {
      if (this.stopped) return;
      ws.send(JSON.stringify({ type: 'start', sessionId, tier }));
    };

    ws.onmessage = (event) => {
      if (this.stopped) return;
      if (event.data instanceof ArrayBuffer) {
        this.handleBinaryFrame(event.data);
        return;
      }
      if (typeof event.data === 'string') {
        this.handleTextFrame(event.data);
      }
    };

    ws.onerror = () => {
      if (!this.stopped) {
        this.cb.onError?.('Voice WebSocket connection error.');
      }
    };

    ws.onclose = () => {
      if (!this.stopped) {
        this.stop();
        this.cb.onClose?.();
      }
    };
  }

  stop() {
    if (this.stopped) return;
    this.stopped = true;
    this.resetVAD();

    if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
      window.speechSynthesis.cancel();
    }

    if (this.ws) {
      try {
        if (this.ws.readyState === WebSocket.OPEN) {
          this.ws.send(JSON.stringify({ type: 'end' }));
        }
        this.ws.close();
      } catch {
        // ignore close errors
      }
      this.ws = null;
    }

    if (this.micStream) {
      for (const track of this.micStream.getTracks()) {
        track.stop();
      }
      this.micStream = null;
    }
    try {
      this.micSource?.disconnect();
      this.micNode?.disconnect();
      this.playerNode?.disconnect();
      this.muteGain?.disconnect();
    } catch {
      // ignore disconnect errors
    }
    this.micSource = null;
    this.micNode = null;
    this.playerNode = null;
    this.muteGain = null;

    if (this.audioCtx) {
      void this.audioCtx.close().catch(() => {});
      this.audioCtx = null;
    }
  }

  private setState(next: VoiceCallState) {
    this.state = next;
    this.cb.onStateChange?.(next);
  }

  private interruptPlayback() {
    this.activeStreamId = '';
    this.playerNode?.port.postMessage({ type: 'clear' });
    if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
      window.speechSynthesis.cancel();
    }
  }

  private resetVAD() {
    this.preRoll = [];
    this.speechChunks = [];
    this.speechDetected = false;
    this.speechStartConfirm = 0;
    this.silentCount = 0;
    this.bargeInHold = 0;
    this.speechChunksCounter = 0;
  }

  private handleMicChunk(chunk: Int16Array, rms: number) {
    if (this.muted || this.stopped) return;
    this.cb.onLevel?.(rms);

    // Barge-in detection while AI is speaking; never buffer speaker bleed into speechChunks.
    if (this.state === 'speaking') {
      if (rms > BARGE_IN_RMS_THRESHOLD) {
        this.bargeInHold++;
        if (this.bargeInHold >= BARGE_IN_HOLD_CHUNKS) {
          this.bargeInHold = 0;
          this.triggerBargeIn();
        }
      } else {
        this.bargeInHold = 0;
      }
      return;
    }

    // Only capture mic utterances while actively listening.
    if (this.state !== 'listening') {
      return;
    }

    if (!this.speechDetected) {
      this.preRoll.push(chunk);
      if (this.preRoll.length > PREROLL_CHUNKS) {
        this.preRoll.shift();
      }
      if (rms > SPEECH_RMS_THRESHOLD) {
        this.speechStartConfirm++;
        if (this.speechStartConfirm >= 2) {
          this.speechDetected = true;
          this.speechStartConfirm = 0;
          this.silentCount = 0;
          this.speechChunks = [...this.preRoll];
          this.preRoll = [];
          this.speechChunksCounter = 1;
        }
      } else {
        this.speechStartConfirm = 0;
      }
      return;
    }

    this.speechChunks.push(chunk);
    this.speechChunksCounter++;

    if (rms <= SILENCE_RMS_THRESHOLD) {
      this.silentCount++;
    } else {
      this.silentCount = 0;
    }

    if (this.silentCount >= SILENCE_END_CHUNKS || this.speechChunksCounter >= MAX_UTTERANCE_CHUNKS) {
      const captured = this.speechChunks;
      const spokeCount = this.speechChunksCounter;
      this.resetVAD();

      if (spokeCount >= MIN_UTTERANCE_CHUNKS && this.ws && this.ws.readyState === WebSocket.OPEN) {
        const wav = encodeWavPCM16(captured, TARGET_INPUT_RATE);
        this.ws.send(wav);
      }
    }
  }

  private handleBinaryFrame(buf: ArrayBuffer) {
    if (buf.byteLength < 18 || !this.playerNode) return;
    const headerBytes = new Uint8Array(buf, 0, 16);
    let len = 16;
    while (len > 0 && (headerBytes[len - 1] === 0 || headerBytes[len - 1] === 32)) {
      len--;
    }
    const streamId = new TextDecoder().decode(headerBytes.subarray(0, len));
    if (!this.activeStreamId || streamId !== this.activeStreamId) {
      return;
    }
    const flags = new DataView(buf).getUint16(16, false);
    if (buf.byteLength > 18) {
      const pcmSlice = buf.slice(18);
      this.playerNode.port.postMessage({ type: 'pcm16', buffer: pcmSlice }, [pcmSlice]);
    }
    if ((flags & 0x0002) !== 0) {
      this.playerNode.port.postMessage({ type: 'end' });
    }
  }

  private handleTextFrame(raw: string) {
    let msg: Record<string, unknown>;
    try {
      msg = JSON.parse(raw) as Record<string, unknown>;
    } catch {
      return;
    }

    switch (msg.type) {
      case 'ready':
      case 'session': {
        if (typeof msg.ttsAvailable === 'boolean') {
          this.ttsAvailable = msg.ttsAvailable;
        }
        if (typeof msg.ttsSampleRate === 'number' && msg.ttsSampleRate > 0) {
          this.ttsSampleRate = msg.ttsSampleRate;
          this.playerNode?.port.postMessage({ type: 'config', inputRate: this.ttsSampleRate });
        }
        this.cb.onReady?.({
          ttsAvailable: this.ttsAvailable,
          ttsSampleRate: this.ttsSampleRate,
        });
        if (typeof msg.sessionId === 'string' && msg.sessionId) {
          this.cb.onSession?.(msg.sessionId);
        }
        if (msg.state === 'listening') {
          this.setState('listening');
        }
        break;
      }
      case 'state': {
        const nextState = msg.state as VoiceCallState;
        if (nextState === 'speaking') {
          this.activeStreamId = typeof msg.streamId === 'string' ? msg.streamId : '';
          if (typeof msg.sampleRate === 'number' && msg.sampleRate > 0) {
            this.ttsSampleRate = msg.sampleRate;
            this.playerNode?.port.postMessage({ type: 'config', inputRate: this.ttsSampleRate });
          }
          this.setState('speaking');
        } else if (nextState) {
          if (nextState === 'listening' && this.activeStreamId) {
            // Let AudioWorklet drained event transition speaking -> listening once buffer empties.
            break;
          }
          this.setState(nextState);
        }
        break;
      }
      case 'tts_done': {
        const sid = typeof msg.streamId === 'string' ? msg.streamId : '';
        if (sid && sid === this.activeStreamId) {
          this.playerNode?.port.postMessage({ type: 'end' });
        }
        break;
      }
      case 'tts_error': {
        this.activeStreamId = '';
        if (typeof msg.error === 'string' && msg.error) {
          this.cb.onError?.(msg.error);
        }
        this.setState('listening');
        break;
      }
      case 'tts_unavailable': {
        if (this.fallbackSpeech && typeof window !== 'undefined' && 'speechSynthesis' in window) {
          const text = typeof msg.text === 'string' ? msg.text.trim() : '';
          if (text) {
            const utter = new SpeechSynthesisUtterance(text);
            utter.lang = 'id-ID';
            window.speechSynthesis.speak(utter);
          }
        }
        break;
      }
      case 'transcript':
        if (typeof msg.text === 'string') {
          this.cb.onTranscript?.(msg.text);
        }
        break;
      case 'user_saved':
        if (msg.data) this.cb.onUserSaved?.(msg.data as AgentMessage);
        break;
      case 'token': {
        const d = msg.data as { delta?: string } | undefined;
        if (d?.delta) this.cb.onToken?.(d.delta);
        break;
      }
      case 'tool_start':
        if (msg.data) this.cb.onToolStart?.(msg.data as AgentToolCall);
        break;
      case 'confirmation_required':
        if (msg.data) this.cb.onConfirmationRequired?.(msg.data as AgentConfirmationRequest);
        break;
      case 'tool_done':
        if (msg.data) {
          this.cb.onToolDone?.(msg.data as { id: string; name: string; status: string; result?: string });
        }
        break;
      case 'media_attached':
        if (msg.data) this.cb.onMediaAttached?.(msg.data as AgentMediaAttachment);
        break;
      case 'done':
        if (msg.data) this.cb.onDone?.(msg.data as AgentMessage);
        break;
      case 'error': {
        const msgText =
          typeof msg.error === 'string'
            ? msg.error
            : ((msg.data as { error?: string } | undefined)?.error ?? 'Voice call error');
        this.cb.onError?.(msgText);
        break;
      }
    }
  }
}
