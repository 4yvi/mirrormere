// Timing of the frames the script takes from the video on the page (grab.js): when to show a frame
// and how many were lost. The page sends only what Chrome told it.

const WINDOW = 10; // s, for how long the fastest delivery is remembered
const CLOCK_JUMP = 50; // ms, all messages in a row are this late if the clocks drifted apart
const JUMP_MESSAGES = 15;
const MAX_SLIP = 60; // ms, a difference above this is a seek, a pause or buffering
const SLIP_FOLLOW = 0.01; // the share of a difference that is accepted at once, the rest is jitter
const RESTART = 1000; // ms, the page's time went back more than this: it is its clock, not jitter
const LOSS_WINDOW = 30_000; // ms
const LOSS_LIMIT = 0.05; // Tab loses up to 1%, but is noticeably blurrier
const LOSS_MIN_FRAMES = 300; // on pause and while buffering there is nothing to judge by

// The shift between the page's clock and ours. Taken from the fastest delivery of the last seconds:
// the clocks themselves cannot be compared, they may drift apart after the Mac sleeps.
export class Clock {
  constructor() {
    this.offset = null; // ms, add to the page's time
    this.best = []; // the best delivery by second: { second, offset }
    this.late = []; // shifts of the latest messages, if all of them were late
  }

  // sent: when the page sent the message, now: when it came.
  observe(sent, now) {
    const offset = now - sent;
    this.late = offset > this.offset + CLOCK_JUMP ? [...this.late, offset] : [];
    if (this.late.length >= JUMP_MESSAGES) {
      this.best = [{ second: Math.floor(now / 1000), offset: Math.min(...this.late) }];
      this.late = [];
    }
    const second = Math.floor(now / 1000);
    const last = this.best.at(-1);
    if (last?.second === second) last.offset = Math.min(last.offset, offset);
    else this.best = [...this.best.filter((b) => b.second > second - WINDOW), { second, offset }];
    this.offset = Math.min(...this.best.map((b) => b.offset));
  }
}

// When frames are shown, in the page's clock. Chrome reports that with jitter, but the place in the video exactly,
// so the step is taken from the video.
export class FrameTimes {
  // shown: ms, when the frame was shown; media: s, its place in the video; rate: speed; video: number of the video.
  next({ video, shown, media, rate }) {
    const place = (media * 1000) / rate;
    const base = shown - place;
    const same = video === this.video && rate === this.rate && Math.abs(base - this.base) < MAX_SLIP;
    this.base = same ? this.base + (base - this.base) * SLIP_FOLLOW : base;
    this.video = video;
    this.rate = rate;
    const time = this.base + place;
    this.time = time > this.time - RESTART ? Math.max(time, this.time + 1) : time;
    return this.time;
  }
}

// How many frames the page showed and how many of them we failed to take.
export class Losses {
  // step: ms between frames on the TV. More frames than that are not needed: in a sped-up video
  // skipping the extra ones is not a loss.
  constructor(step) {
    this.step = step;
    this.last = null;
    this.total = { due: 0, lost: 0 }; // for the summary, reset by whoever writes it
    this.window = { since: null, due: 0, lost: 0 };
    this.bad = 0; // bad windows in a row
  }

  // presented: counter of the shown frames of this video.
  add({ video, shown, presented }) {
    const last = this.last;
    this.last = { video, shown, presented };
    if (last?.video !== video) return;
    const frames = presented - last.presented;
    const gap = shown - last.shown;
    if (frames <= 0 || gap <= 0) return;
    const due = Math.max(1, Math.round(gap / Math.max(gap / frames, this.step)));
    for (const count of [this.total, this.window]) {
      count.due += due;
      count.lost += due - 1;
    }
  }

  // The share of losses if it stays above the limit for two windows in a row, otherwise null.
  verdict(now) {
    this.window.since ??= now;
    if (now - this.window.since < LOSS_WINDOW) return null;
    const { due, lost } = this.window;
    this.window = { since: now, due: 0, lost: 0 };
    if (due < LOSS_MIN_FRAMES) return null;
    this.bad = lost / due > LOSS_LIMIT ? this.bad + 1 : 0;
    return this.bad >= 2 ? lost / due : null;
  }
}
