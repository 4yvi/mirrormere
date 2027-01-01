// Frames of the tab or of the video itself: cuts the needed part out of each and gives out the one that was
// on the screen at a given moment.
import { Cadence } from './cadence.js';

const SLOTS = 32; // finished frames: more than half a second at 60 fps and 0.27 s at 120

export class Picture {
  // area: the answer of videoArea from stretch.js. Without it the whole frame is taken.
  // frameRate: how many frames per second we give out.
  constructor(width, height, frameRate, area) {
    this.width = width;
    this.height = height;
    this.area = area;
    this.size = ''; // capture size, for the summary
    this.source = null; // what was cut out of the capture, for the summary
    this.arrived = 0;
    this.unshown = 0;
    this.clockOffset = 0;
    this.cadence = new Cadence(1000 / frameRate);
    this.free = Array.from({ length: SLOTS }, () => {
      const canvas = new OffscreenCanvas(width, height);
      return { canvas, context: canvas.getContext('2d', { alpha: false }), time: -Infinity, shown: false, video: false };
    });
    this.queue = [this.free.pop()]; // by time; the first one is on the screen now
    this.queue[0].context.fillRect(0, 0, width, height);
    this.queue[0].shown = true;
  }

  // time: timestamp of the frame in the source's clock, offset: what to add to get performance.now, ms.
  // Copies the frame to a canvas and closes it at once: the source has few buffers of its own.
  add(frame, time, offset) {
    this.arrived++;
    const slot = this.free.pop() ?? this.retire();
    this.clockOffset = offset;
    slot.time = this.cadence.add(time) + offset;
    slot.shown = false;
    slot.video = Boolean(this.area?.rect); // a page without a video needs no brightness correction
    this.draw(slot.context, frame);
    frame.close();
    this.queue.push(slot);
  }

  // The last frame with a timestamp not later than time (ms by performance.now). Output moments are shifted by
  // a few milliseconds so that the border between them does not fall on the frames themselves.
  at(time) {
    time += this.cadence.align(time - this.clockOffset);
    while (this.queue.length > 1 && this.queue[1].time <= time) this.free.push(this.retire());
    this.queue[0].shown = true;
    return this.queue[0];
  }

  retire() {
    const slot = this.queue.shift();
    if (!slot.shown) this.unshown++;
    return slot;
  }

  draw(context, frame) {
    const { displayWidth, displayHeight } = frame;
    this.size = `${displayWidth}x${displayHeight}`;
    let source = { x: 0, y: 0, width: displayWidth, height: displayHeight };
    if (this.area?.rect) {
      // Chrome fits the tab into the capture frame and may add its own bars at the edges.
      const { pageWidth, pageHeight, rect } = this.area;
      const page = fit(pageWidth, pageHeight, displayWidth, displayHeight);
      const scale = page.width / pageWidth;
      source = {
        x: page.x + rect.x * scale,
        y: page.y + rect.y * scale,
        width: rect.width * scale,
        height: rect.height * scale,
      };
    }
    this.source = source;
    const target = fit(source.width, source.height, this.width, this.height);
    context.fillRect(0, 0, this.width, this.height);
    context.drawImage(
      frame,
      source.x, source.y, source.width, source.height,
      target.x, target.y, target.width, target.height,
    );
  }
}

// Fits a rectangle into a box, centered, without distortion.
function fit(width, height, boxWidth, boxHeight) {
  const scale = Math.min(boxWidth / width, boxHeight / height);
  const w = width * scale;
  const h = height * scale;
  return { x: (boxWidth - w) / 2, y: (boxHeight - h) / 2, width: w, height: h };
}
