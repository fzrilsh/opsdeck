class MicCaptureProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.targetRate = 16000;
    this.chunkSamples = 512; // 32ms @ 16kHz
    this.out = new Int16Array(this.chunkSamples);
    this.outIdx = 0;
    this.energySum = 0;
    this.accSum = 0;
    this.accWeight = 0;
  }

  process(inputs) {
    const input = inputs[0];
    if (!input || input.length === 0 || !input[0] || input[0].length === 0) {
      return true;
    }
    const ch = input[0];
    const step = sampleRate / this.targetRate;

    if (Math.abs(step - 1) < 0.001) {
      for (let i = 0; i < ch.length; i++) {
        this.pushSample(ch[i]);
      }
      return true;
    }

    // Anti-aliased fractional box-average decimation from hardware sampleRate to 16kHz.
    for (let i = 0; i < ch.length; i++) {
      const x = ch[i];
      let rem = 1.0;
      while (this.accWeight + rem >= step) {
        const need = step - this.accWeight;
        if (need > 0) {
          this.accSum += x * need;
        }
        this.pushSample(this.accSum / step);
        this.accSum = 0;
        this.accWeight = 0;
        rem -= need;
      }
      if (rem > 0) {
        this.accSum += x * rem;
        this.accWeight += rem;
      }
    }
    return true;
  }

  pushSample(val) {
    let clamped = val;
    if (clamped > 1) clamped = 1;
    else if (clamped < -1) clamped = -1;
    this.energySum += clamped * clamped;
    this.out[this.outIdx++] = Math.round(clamped * 32767);

    if (this.outIdx >= this.chunkSamples) {
      const rms = Math.sqrt(this.energySum / this.chunkSamples);
      const copy = this.out;
      this.port.postMessage({ type: 'chunk', pcm16: copy.buffer, rms }, [copy.buffer]);
      this.out = new Int16Array(this.chunkSamples);
      this.outIdx = 0;
      this.energySum = 0;
    }
  }
}

registerProcessor('mic-capture-processor', MicCaptureProcessor);
