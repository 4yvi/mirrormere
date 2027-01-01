// Encodes picture and sound and sends them to the helper. The picture is frames of the video from the page or
// a capture of the tab, the sound always comes from the tab. The audio clock rules: the count of audio samples
// sets both the audio timestamps and the moments of video frames, so they never drift apart.
import { Picture } from './picture.js';
import { Tone } from './tone.js';
import { VideoFeed } from './video.js';

const KEY_INTERVAL = 500_000; // µs
const AUDIO_CHUNK = 1024; // samples, one AAC frame
const AUDIO_SHIFT = 40_000; // µs, how much later than the picture the sound is in the stream
const AUDIO_BLOCK = 512; // samples, a portion of sound from pcm-worklet.js
// Where the picture comes from. delay: ms, how far it is behind the page, a margin for uneven delivery;
// hold: how many portions the sound is held for. lips: a measured correction to delay, so that lips match
// the sound at any frame rate. queue: how many frames may wait for the encoder.
const SOURCES = {
  tab: { queue: 8, delay: 100, hold: 3, lips: { slow: 0, fast: 37 } },
  // A busy page delivers frames late, so the margin is larger. The long queue is for a change of video
  // or size: the Mac's encoder is busy at that time.
  video: { queue: 30, delay: 300, hold: 22, lips: { slow: 0, fast: 37 } },
};
const SLOW = 1000 / 24; // ms between frames, for lips.slow
const FAST = 1000 / 60; // for lips.fast
const STEADY_FRAMES = 30; // how many frames in a row a rate has to hold before we believe it
const MAX_CLOCK_ERROR = 0.2; // s, allowed difference between the audio clock and the real one
const MAX_SILENCE = 2; // s, beyond this we do not catch up with silence but shift the clock
const LAG_SMOOTHING = 0.01; // about a second
const MAX_SOCKET_QUEUE = 1_500_000; // bytes, more than a second of video
const STATS_INTERVAL = 10_000; // ms

let media;
let socket;
let videoEncoder;
let audioEncoder;
let picture;
let tone;
let feed; // video frames from the page, while we show them
let source = SOURCES.video;
let lips = 0; // ms, the current correction
let steady = { rate: null, frames: 0 };

let startedAt;
let samples = 0; // how many audio samples are already in the stream
let smoothLag = null; // s, smoothed lag of the audio clock
let held = []; // portions of sound waiting for their picture
let heldSize = 0;
let pending = []; // portions of sound that do not add up to AUDIO_CHUNK yet
let pendingSize = 0;
let encodedSamples = 0;
let nextFrame = 0;
let lastKey = -Infinity;
let keyWanted = false;

let lastSlot = null;
let repeats = 0; // how many times in a row lastSlot was shown
let output = { time: null, frame: null }; // the last picture given to the encoder
let stats = newStats();

self.onmessage = ({ data }) => {
  if (data.type === 'needKey') keyWanted = true;
  if (data.type === 'area' && picture && !feed) picture.area = data.area;
  if (data.type === 'frame') feed?.add(data);
  if (data.type === 'tab') showTab(data);
  if (data.type === 'start') start(data).catch((e) => fail({ code: 'encoding', args: [e.message] }));
};

async function start({ media: settings, url, pcm }) {
  media = settings;
  // Portions that came before the show are not needed: they would pile up and arrive all at once.
  pcm.onmessage = ({ data }) => onPcm(data);
  picture = new Picture(media.width, media.height, media.frameRate);
  tone = new Tone(media.width, media.height);
  feed = new VideoFeed(picture, {
    needKey: () => postMessage({ type: 'needKey' }),
    onLost: (reason) => postMessage({ type: 'lost', reason }),
  });
  useSource(SOURCES.video);

  socket = new WebSocket(url);
  await new Promise((resolve) => {
    socket.onopen = resolve;
    socket.onerror = () => fail({ code: 'noHelperLink' });
  });
  socket.onerror = null;
  socket.onclose = () => fail({ code: 'helperClosed' });

  videoEncoder = new VideoEncoder({
    output: (chunk) => send(1, chunk),
    error: (e) => fail({ code: 'videoEncoder', args: [e.message] }),
  });
  videoEncoder.configure({
    codec: media.codec,
    width: media.width,
    height: media.height,
    framerate: media.frameRate,
    bitrate: media.videoBitrate,
    latencyMode: 'realtime',
    hardwareAcceleration: 'prefer-hardware',
    avc: { format: 'annexb' },
  });
  audioEncoder = new AudioEncoder({
    output: (chunk) => send(2, chunk),
    error: (e) => fail({ code: 'audioEncoder', args: [e.message] }),
  });
  audioEncoder.configure({
    codec: 'mp4a.40.2',
    sampleRate: media.sampleRate,
    numberOfChannels: 2,
    bitrate: media.audioBitrate,
    aac: { format: 'adts' },
  });

  // The Mac's encoder takes up to 2 seconds for the first frame. Warm it up before the show.
  const warmUp = new VideoFrame(tone.apply(picture.queue[0].canvas), { timestamp: -1_000_000 });
  videoEncoder.encode(warmUp, { keyFrame: true });
  warmUp.close();
  await videoEncoder.flush();

  startedAt = performance.now();
  stats = newStats();
  setInterval(fillSilence, 20);
  setInterval(reportStats, STATS_INTERVAL);
}

// From here on the captured tab is shown. The stream to the TV is not interrupted.
function showTab({ area, frames }) {
  feed.close();
  feed = null;
  picture.area = area;
  useSource(SOURCES.tab);
  readFrames(frames).catch((e) => fail({ code: 'tabFrames', args: [e.message] }));
}

async function readFrames(frames) {
  const reader = frames.getReader();
  let offset = Infinity;
  for (;;) {
    const { value: frame, done } = await reader.read();
    if (done) return;
    // The timestamp of a frame is converted to the performance.now clock by the fastest delivery.
    const time = frame.timestamp / 1000;
    const delivery = performance.now() - time;
    // A jump of more than a second: the capture clock started over.
    if (delivery < offset || delivery > offset + 1000) offset = delivery;
    picture.add(frame, time, offset);
  }
}

// Sound waits as long as the picture. When the source changes, audio timestamps go on without a gap,
// only the length of the queue changes.
function useSource(next) {
  source = next;
  steady = { rate: null, frames: 0 };
  lips = 0;
  const size = source.hold * AUDIO_BLOCK;
  while (heldSize > size) heldSize -= held.shift().length / 2;
  while (heldSize < size) {
    held.unshift(new Float32Array(AUDIO_BLOCK * 2));
    heldSize += AUDIO_BLOCK;
  }
}

// How far the picture is behind the page, ms. The rarer the frames, the later Chrome delivers them.
function pictureDelay() {
  const { rate } = picture.cadence;
  steady = { rate, frames: rate === steady.rate ? steady.frames + 1 : 0 };
  if (steady.frames === STEADY_FRAMES) {
    const { slow, fast } = source.lips;
    // The rate is unknown when the video is sped up: then take the average step.
    const gap = rate ? 1000 / rate : picture.cadence.averageGap();
    const share = Math.min(1, Math.max(0, (SLOW - gap) / (SLOW - FAST)));
    lips = slow + (fast - slow) * share;
  }
  return source.delay + lips;
}

// By how many seconds the sound in the stream is behind real time.
function clockLag() {
  return (performance.now() - startedAt) / 1000 - samples / media.sampleRate;
}

function onPcm(block) {
  // Before the show sound is not needed, and sound that catches up with inserted silence is redundant.
  if (startedAt === undefined || clockLag() < -MAX_CLOCK_ERROR) {
    stats.dropped++;
    return;
  }
  const lag = clockLag();
  smoothLag = smoothLag === null ? lag : smoothLag + (lag - smoothLag) * LAG_SMOOTHING;
  addAudio(block);
}

function fillSilence() {
  const excess = clockLag() - MAX_SILENCE;
  if (excess > 0) {
    // The Mac slept or hung for long: the missed time is not put into the stream.
    startedAt += excess * 1000;
  }
  while (clockLag() > MAX_CLOCK_ERROR) {
    // The lag after the insert: the smoothed one went stale while there was no sound.
    smoothLag = clockLag() - AUDIO_CHUNK / media.sampleRate;
    addAudio(new Float32Array(AUDIO_CHUNK * 2));
    stats.silence++;
  }
}

// block: the left channel, then the right one.
function addAudio(block) {
  const size = block.length / 2;
  samples += size;
  held.push(block);
  heldSize += size;
  while (heldSize - held[0].length / 2 >= source.hold * AUDIO_BLOCK) {
    const ready = held.shift();
    heldSize -= ready.length / 2;
    pending.push(ready);
    pendingSize += ready.length / 2;
  }
  if (pendingSize >= AUDIO_CHUNK) encodeAudio();
  while (nextFrame * media.sampleRate <= samples * media.frameRate) encodeFrame();
}

function encodeAudio() {
  const data = new Float32Array(pendingSize * 2);
  let offset = 0;
  for (const block of pending) {
    const size = block.length / 2;
    data.set(block.subarray(0, size), offset);
    data.set(block.subarray(size), pendingSize + offset);
    offset += size;
  }
  const chunk = new AudioData({
    format: 'f32-planar',
    sampleRate: media.sampleRate,
    numberOfChannels: 2,
    numberOfFrames: pendingSize,
    timestamp: Math.round((encodedSamples * 1e6) / media.sampleRate),
    data,
  });
  audioEncoder.encode(chunk);
  chunk.close();
  encodedSamples += pendingSize;
  pending = [];
  pendingSize = 0;
}

function encodeFrame() {
  const seconds = nextFrame++ / media.frameRate;
  const timestamp = Math.round(seconds * 1e6);
  // The moment of a frame is converted from the audio clock to the real one: picture timestamps are in it.
  const slot = picture.at(startedAt + (seconds + smoothLag) * 1000 - pictureDelay());
  repeats = slot === lastSlot ? repeats + 1 : 1;
  lastSlot = slot;
  stats.maxRepeats = Math.max(stats.maxRepeats, repeats);

  const queue = videoEncoder.encodeQueueSize;
  stats.maxQueue = Math.max(stats.maxQueue, queue);
  if (queue >= source.queue || socket.bufferedAmount > MAX_SOCKET_QUEUE) {
    stats.skipped++;
    return;
  }
  const keyFrame = keyWanted || timestamp - lastKey >= KEY_INTERVAL;
  if (keyFrame) {
    lastKey = timestamp;
    keyWanted = false;
  }
  if (slot.time !== output.time) {
    output.frame?.close();
    output = { time: slot.time, frame: new VideoFrame(slot.video ? tone.apply(slot.canvas) : slot.canvas, { timestamp }) };
  }
  // A repeat takes the same picture without copying.
  const frame = new VideoFrame(output.frame, { timestamp });
  videoEncoder.encode(frame, { keyFrame });
  frame.close();
  stats.encoded++;
}

// Frame: type, flags, 8 bytes of timestamp in µs, data.
function send(type, chunk) {
  if (startedAt === undefined || socket.readyState !== WebSocket.OPEN) return;
  const message = new Uint8Array(10 + chunk.byteLength);
  message[0] = type;
  message[1] = type === 1 && chunk.type === 'key' ? 1 : 0;
  const timestamp = type === 2 ? chunk.timestamp + AUDIO_SHIFT : chunk.timestamp;
  new DataView(message.buffer).setBigInt64(2, BigInt(timestamp));
  chunk.copyTo(message.subarray(10));
  socket.send(message);
}

function newStats() {
  if (picture) picture.arrived = picture.unshown = 0;
  return { since: performance.now(), encoded: 0, skipped: 0, silence: 0, dropped: 0, maxQueue: 0, maxRepeats: 0 };
}

function reportStats() {
  const seconds = (performance.now() - stats.since) / 1000;
  const text = [
    `encoded ${(stats.encoded / seconds).toFixed(1)} fps`,
    `${feed ? 'from the video' : 'from the tab'} ${(picture.arrived / seconds).toFixed(1)} fps`,
    `skipped ${stats.skipped}`,
    `same frame up to ${stats.maxRepeats} times in a row`,
    `not shown ${picture.unshown}`,
    `encoder queue up to ${stats.maxQueue}`,
    `${socket.bufferedAmount} bytes in the socket`,
    feed ? feed.summary(source.delay + lips) : describePicture(),
    `lip correction ${Math.round(lips)} ms`,
    `silence inserted ${stats.silence}`,
    `sound portions dropped ${stats.dropped}`,
  ].join(', ');
  postMessage({ type: 'stats', text });
  stats = newStats();
}

// Sizes at every step: they show where bars came from.
function describePicture() {
  const { area, size, source } = picture;
  const rect = source && [source.width, source.height, source.x, source.y].map(Math.round);
  return (
    `tab ${area ? `${area.pageWidth}x${area.pageHeight}` : '?'}, video ${area?.video ?? '?'}, capture ${size}, ` +
    (area?.rect ? 'cut out' : 'not cut out, taken') +
    (rect ? ` ${rect[0]}x${rect[1]} at ${rect[2]},${rect[3]}` : ' nothing')
  );
}

function fail(reason) {
  postMessage({ type: 'error', reason });
}
