// Gives out the tab's sound in portions of 512 samples. When the tab is silent, gives out silence.
const BLOCK = 512;

class PcmTap extends AudioWorkletProcessor {
  constructor() {
    super();
    this.reset();
  }

  reset() {
    this.block = new Float32Array(BLOCK * 2); // the left channel, then the right one
    this.filled = 0;
  }

  process([input]) {
    if (input.length > 0) {
      this.block.set(input[0], this.filled);
      this.block.set(input[1] ?? input[0], BLOCK + this.filled);
    }
    this.filled += 128;
    if (this.filled === BLOCK) {
      this.port.postMessage(this.block, [this.block.buffer]);
      this.reset();
    }
    return true;
  }
}

registerProcessor('pcm-tap', PcmTap);
