class PcmPlayerProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.capacity = 360000; // 15 seconds @ 24kHz mono
    this.buffer = new Float32Array(this.capacity);
    this.readIdx = 0;
    this.writeIdx = 0;
    this.count = 0;
    this.endSignaled = false;
    this.inputRate = 24000;
    this.prebufferSamples = Math.round(this.inputRate * 0.24); // 240ms jitter buffer
    this.rebufferSamples = Math.round(this.inputRate * 0.12); // 120ms recovery buffer
    this.primed = false;
    this.needRebuffer = false;
    this.lastOut = 0;
    this.pos = 0;
    this.curSample = 0;
    this.nextSample = 0;
    this.hasCur = false;

    this.port.onmessage = (event) => {
      const msg = event.data;
      if (!msg || typeof msg !== 'object') return;
      if (msg.type === 'config' && typeof msg.inputRate === 'number' && msg.inputRate > 0) {
        this.inputRate = msg.inputRate;
        this.prebufferSamples = Math.round(this.inputRate * 0.24);
        this.rebufferSamples = Math.round(this.inputRate * 0.12);
        return;
      }
      if (msg.type === 'clear') {
        this.readIdx = 0;
        this.writeIdx = 0;
        this.count = 0;
        this.pos = 0;
        this.curSample = 0;
        this.nextSample = 0;
        this.hasCur = false;
        this.endSignaled = false;
        this.primed = false;
        this.needRebuffer = false;
        this.lastOut = 0;
        return;
      }
      if (msg.type === 'end') {
        this.endSignaled = true;
        return;
      }
      if (msg.type === 'pcm16' && msg.buffer) {
        const view = new DataView(msg.buffer);
        const samples = Math.floor(view.byteLength / 2);
        this.endSignaled = false;
        for (let i = 0; i < samples; i++) {
          const sample = view.getInt16(i * 2, true) / 32768.0;
          if (this.count === this.capacity) {
            this.readIdx = (this.readIdx + 1) % this.capacity;
            this.count--;
          }
          this.buffer[this.writeIdx] = sample;
          this.writeIdx = (this.writeIdx + 1) % this.capacity;
          this.count++;
        }
      }
    };
  }

  popSample() {
    if (this.count <= 0) return null;
    const s = this.buffer[this.readIdx];
    this.readIdx = (this.readIdx + 1) % this.capacity;
    this.count--;
    return s;
  }

  process(_inputs, outputs) {
    const output = outputs[0];
    if (!output || output.length === 0) return true;
    const ch0 = output[0];
    const frames = ch0.length;

    if (!this.primed) {
      const targetThreshold = this.needRebuffer ? this.rebufferSamples : this.prebufferSamples;
      if (this.count >= targetThreshold || (this.endSignaled && (this.count > 0 || this.hasCur))) {
        this.primed = true;
        this.needRebuffer = false;
      } else {
        for (let i = 0; i < frames; i++) {
          this.lastOut *= 0.92;
          ch0[i] = this.lastOut;
        }
        if (Math.abs(this.lastOut) < 1e-5) {
          this.lastOut = 0;
        }
        for (let c = 1; c < output.length; c++) {
          output[c].set(ch0);
        }
        if (this.endSignaled && this.count === 0 && !this.hasCur) {
          this.endSignaled = false;
          this.primed = false;
          this.needRebuffer = false;
          this.lastOut = 0;
          this.port.postMessage({ type: 'drained' });
        }
        return true;
      }
    }

    const ratio = this.inputRate / sampleRate;

    if (Math.abs(ratio - 1) < 0.001) {
      for (let i = 0; i < frames; i++) {
        const s = this.popSample();
        if (s !== null) {
          this.lastOut = s;
          ch0[i] = s;
        } else {
          if (!this.endSignaled && this.primed) {
            this.primed = false;
            this.needRebuffer = true;
          }
          this.lastOut *= 0.92;
          ch0[i] = this.lastOut;
        }
      }
    } else {
      for (let i = 0; i < frames; i++) {
        if (!this.hasCur) {
          const first = this.popSample();
          if (first === null) {
            if (!this.endSignaled && this.primed) {
              this.primed = false;
              this.needRebuffer = true;
            }
            this.lastOut *= 0.92;
            ch0[i] = this.lastOut;
            continue;
          }
          this.curSample = first;
          const second = this.popSample();
          this.nextSample = second !== null ? second : first;
          this.hasCur = true;
          this.pos = 0;
        }
        const outSample = this.curSample + (this.nextSample - this.curSample) * this.pos;
        this.lastOut = outSample;
        ch0[i] = outSample;
        this.pos += ratio;
        while (this.pos >= 1) {
          this.pos -= 1;
          this.curSample = this.nextSample;
          const nxt = this.popSample();
          if (nxt === null) {
            this.hasCur = false;
            this.pos = 0;
            break;
          }
          this.nextSample = nxt;
        }
      }
    }

    if (Math.abs(this.lastOut) < 1e-5) {
      this.lastOut = 0;
    }

    for (let c = 1; c < output.length; c++) {
      output[c].set(ch0);
    }

    if (this.endSignaled && this.count === 0 && !this.hasCur) {
      this.endSignaled = false;
      this.primed = false;
      this.needRebuffer = false;
      this.lastOut = 0;
      this.port.postMessage({ type: 'drained' });
    }
    return true;
  }
}

registerProcessor('pcm-player-processor', PcmPlayerProcessor);
