// Puts the frames of the tab on an even output grid without repeats and gaps. Chrome's timestamps jitter by
// a few milliseconds, and sometimes all of them shift at once. When such a frame lands right on the border
// between two output moments, one frame is shown twice and its neighbour is lost.

const RATES = [120, 60, 50, 30, 25, 24]; // fps, frame steps we recognize
const RATE_ERROR = 0.02; // a share, this covers 23.976, 29.97 and 59.94 too
const RECENT = 30; // frames used to judge the step and the phase
const LOST = 1.8; // steps since the last frame: closer is a late timestamp, farther is a lost frame
const FOLLOW = 0.05; // the share of a timestamp's deviation from the even step that is accepted at once
const MAX_JITTER = 20; // ms, a deviation above this is no longer jitter
const CROWDED = 0.25; // how crowded the border is when it is time to shift the grid
const PHASES = 24; // how many positions of the grid are compared

export class Cadence {
  // step: ms between output moments.
  constructor(step) {
    this.step = step;
    this.raw = []; // capture timestamps
    this.smooth = []; // the same on an even step
    this.rate = null; // fps, the frame rate we recognized
    this.phase = 0; // ms, shift of the grid; never more than 0.75 of a step, otherwise lips go out of sync
  }

  // Takes the timestamp of a frame (ms) and returns it without jitter.
  add(time) {
    if (time <= this.raw.at(-1)) this.raw = []; // the capture clock started over
    this.raw = [...this.raw, time].slice(-RECENT - 1);
    const period = this.period();
    const last = this.smooth.at(-1);
    let smooth = time;
    if (period) {
      const expected = last + this.steps((time - last) / period) * period;
      const error = time - expected;
      if (Math.abs(error) < MAX_JITTER) smooth = expected + error * FOLLOW;
    }
    this.smooth = [...this.smooth, smooth].slice(-RECENT);
    return smooth;
  }

  // How many steps the frame is from the last one. One late timestamp must not drag the whole grid along:
  // it keeps its own place, and if it took someone else's, it shares it with the next frame.
  steps(gap) {
    if (gap < 0.3) return 0;
    return gap < LOST ? 1 : Math.round(gap);
  }

  // The step of the frames if they come evenly at one of the known rates, otherwise null.
  period() {
    this.rate = null;
    const gaps = this.raw.slice(1).map((time, i) => time - this.raw[i]);
    if (gaps.length < RECENT / 3) return null;
    const middle = gaps.toSorted((a, b) => a - b)[gaps.length >> 1];
    // A film on a 60 Hz screen comes in steps of 33 and 50 ms, and a dropped frame gives a double step.
    const even = gaps.filter((gap) => gap > middle * 0.6 && gap < middle * 1.6);
    if (even.length < gaps.length * 0.8) return null;
    const average = even.reduce((sum, gap) => sum + gap, 0) / even.length;
    this.rate = RATES.find((r) => Math.abs((average * r) / 1000 - 1) < RATE_ERROR) ?? null;
    return this.rate && 1000 / this.rate;
  }

  // The average step of the latest frames, ms.
  averageGap() {
    return this.raw.length < 2 ? this.step : (this.raw.at(-1) - this.raw[0]) / (this.raw.length - 1);
  }

  // The shift of the grid that keeps frames farthest from its borders. time: the output moment in the capture clock.
  // Changes only when frames come close to a border: every crossing of a frame is a repeat or a gap.
  align(time) {
    if (this.smooth.length < RECENT / 3) return this.phase;
    const limit = this.step * 0.75;
    const crowd = this.crowd(time + this.phase);
    const outside = Math.abs(this.phase) > limit;
    if (crowd < CROWDED && !outside) return this.phase;
    let best = { crowd: Infinity };
    for (let i = 0; i < PHASES; i++) {
      const phase = (i / PHASES - 0.5) * this.step;
      const found = { phase, crowd: this.crowd(time + phase) };
      if (found.crowd < best.crowd) best = found;
    }
    if (best.crowd > crowd * 0.6 && !outside) return this.phase;
    // The same grid repeats every step: take the one closest to the current one.
    const turns = Math.round((this.phase - best.phase) / this.step);
    const nearest = best.phase + turns * this.step;
    this.phase = Math.abs(nearest) <= limit ? nearest : best.phase;
    return this.phase;
  }

  // How close the latest frames are to the borders of the grid: 0 far, 1 right on the border.
  crowd(time) {
    const closeness = this.smooth.map((smooth) => {
      const turns = (smooth - time) / this.step;
      return (1 - 2 * Math.abs(turns - Math.round(turns))) ** 4;
    });
    return closeness.reduce((sum, c) => sum + c, 0) / closeness.length;
  }
}
