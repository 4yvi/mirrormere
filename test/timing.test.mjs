import test from 'node:test';
import assert from 'node:assert/strict';
import { Losses } from '../ext/timing.js';

const STEP = 1000 / 60;

// Seconds of a show: the page is busy for busy seconds of each, the video's frames come rate times a second.
function play(losses, seconds, rate, busy) {
  let verdict = null;
  for (let i = 1; i <= seconds * rate; i++) {
    const shown = (i * 1000) / rate;
    if (shown % 1000 >= busy * 1000) losses.add({ video: 1, shown, presented: i });
    verdict ??= losses.verdict(shown);
  }
  return verdict;
}

test('losses: a busy page is refused after two windows, a sped-up video is not', () => {
  const losses = new Losses(STEP);
  assert.equal(play(losses, 50, 60, 0.1), null);
  assert.ok(Math.abs(play(new Losses(STEP), 65, 60, 0.1) - 0.1) < 0.03);

  const fast = new Losses(STEP); // 120 fps, every second one is taken
  for (let i = 1; i <= 600; i++) fast.add({ video: 1, shown: i * STEP, presented: i * 2 });
  assert.equal(fast.total.lost, 0);
});
