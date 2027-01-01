// Video frames from the page: grab.js encodes them there, here they are decoded and given to Picture.
// From then on all is as with Tab: an even 60 frames per second, 1920x1080, bars.
import { Clock, FrameTimes, Losses } from './timing.js';

const MAX_FAILURES = 5; // decoding failures in a row

export class VideoFeed {
  // needKey asks the page for a frame to start from; onLost: showing this way failed.
  constructor(picture, { needKey, onLost }) {
    this.picture = picture;
    this.needKey = needKey;
    this.onLost = onLost;
    this.clock = new Clock();
    this.times = new FrameTimes();
    this.losses = new Losses(picture.cadence.step);
    this.decoder = null;
    this.config = ''; // what the decoder is set up for
    this.failures = 0;
    this.size = '';
    this.resetStats();
  }

  add(m) {
    if (m.start) this.restart();
    const now = performance.now();
    this.clock.observe(m.sent, now);
    const time = this.times.next(m);
    this.losses.add(m);
    this.size = m.size;
    this.stats.bytes += m.data.length * 0.75;
    this.stats.age = Math.max(this.stats.age, now - time - this.clock.offset);
    const share = this.losses.verdict(now);
    if (share !== null) return this.onLost({ code: 'pageBusy', args: [Math.round(share * 100)] });

    if (m.key && !m.config) return this.failed(new Error('no decoder config'));
    if (!this.decoder) {
      if (!m.key) return this.needKey();
      this.open();
    }
    try {
      const config = JSON.stringify(m.config);
      if (m.config && config !== this.config) this.decoder.configure({ ...m.config, optimizeForLatency: true });
      this.config = config ?? this.config;
      this.decoder.decode(
        new EncodedVideoChunk({
          type: m.key ? 'key' : 'delta',
          timestamp: Math.round(time * 1000),
          data: Uint8Array.fromBase64(m.data),
        }),
      );
    } catch (e) {
      this.failed(e);
    }
  }

  // A new script on the page: it has another clock and another count of videos.
  restart() {
    this.close();
    this.clock = new Clock();
    this.times = new FrameTimes();
    this.losses.last = null;
  }

  open() {
    const decoder = new VideoDecoder({
      output: (frame) => {
        this.failures = 0;
        if (this.decoder === decoder) this.picture.add(frame, frame.timestamp / 1000, this.clock.offset);
        else frame.close();
      },
      error: (e) => {
        if (this.decoder === decoder) this.failed(e);
      },
    });
    this.decoder = decoder;
  }

  // On a long pause Chrome takes an idle decoder away, then a new one is needed.
  failed(e) {
    this.close();
    if (++this.failures >= MAX_FAILURES) this.onLost({ code: 'framesUndecodable', args: [e.message] });
    else this.needKey();
  }

  close() {
    if (this.decoder && this.decoder.state !== 'closed') this.decoder.close();
    this.decoder = null;
    this.config = '';
  }

  resetStats() {
    this.losses.total = { due: 0, lost: 0 };
    this.stats = { since: performance.now(), bytes: 0, age: 0, offset: this.clock.offset };
  }

  // delay: ms, how far the picture is behind the page.
  summary(delay) {
    const { since, bytes, age, offset } = this.stats;
    const seconds = (performance.now() - since) / 1000;
    const { due, lost } = this.losses.total;
    const clock = this.clock.offset ?? 0;
    const text = [
      `took ${due - lost} of ${due} video frames, lost ${lost}`,
      `source size ${this.size || 'unknown'}`,
      `from the page ${((bytes * 8) / seconds / 1e6).toFixed(1)} Mbit/s`,
      `a frame travels up to ${Math.round(age)} ms of ${Math.round(delay)}`,
      `clock shift ${clock.toFixed(1)} ms, changed in this time by ${(clock - (offset ?? clock)).toFixed(1)}`,
    ].join(', ');
    this.resetStats();
    return text;
  }
}
