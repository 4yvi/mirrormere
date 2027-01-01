import test from 'node:test';
import assert from 'node:assert/strict';
import { Cadence } from '../ext/cadence.js';

const STEP = 1000 / 60;

// How many output moments in a row each frame stays. Timestamps jitter by ±3 ms and fall
// right on the border of the grid: without smoothing this is the worst case.
function holds(rate, late = () => 0) {
  const cadence = new Cadence(STEP);
  const shown = new Map();
  const queue = [];
  let frame = 0;
  for (let tick = 0; tick < 1200; tick++) {
    const now = tick * STEP;
    for (; (frame * 1000) / rate <= now + 100; frame++) {
      const jitter = 3 * Math.sin(frame * 2.4) + late(frame);
      queue.push({ frame, time: cadence.add((frame * 1000) / rate + jitter) });
    }
    const time = now + cadence.align(now);
    while (queue.length > 1 && queue[1].time <= time) queue.shift();
    if (tick > 60) shown.set(queue[0].frame, (shown.get(queue[0].frame) ?? 0) + 1);
  }
  const frames = [...shown.keys()];
  assert.equal(frames.at(-1) - frames[0], frames.length - 1, 'frames were skipped');
  return [...shown.values()].slice(1, -1);
}

test('60 and 30 fps fit without repeats and gaps', () => {
  assert.deepEqual([...new Set(holds(60))], [1]);
  assert.deepEqual([...new Set(holds(30))], [2]);
});

test('24 fps alternates 2 and 3', () => {
  const counts = holds(24);
  assert.ok(counts.every((n, i) => n + (counts[i + 1] ?? 5 - n) === 5), counts.join(' '));
});

test('a late timestamp does not shift the grid', () => {
  assert.deepEqual([...new Set(holds(60, (frame) => (frame === 600 ? 10 : 0)))], [1]);
});
