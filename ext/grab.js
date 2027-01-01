// Takes frames right from the video on the page: in the size the player plays, without capturing the screen.
// A frame is encoded on the page and goes to offscreen.js, bypassing the service worker.
import { runOnPage, MAIN } from './stretch.js';
import { MEDIA } from './config.js';

// Finds the frame with the main video and checks that its frames can be read. Returns { frameId } or { refusal }.
// wait: a video may appear later, for example after going to another page.
export async function findGrab(tabId) {
  const found = await runOnPage({ target: { tabId, allFrames: true }, func: probeVideo });
  const pages = found.filter((f) => f.result).map((f) => ({ ...f.result, frameId: f.frameId }));
  const best = pages.filter((p) => p.playing > 0).sort((a, b) => b.playing - a.playing)[0];
  const open = new Set(pages.map((p) => p.host));
  const closed = pages.flatMap((p) => p.frames).filter((f) => !open.has(f.host));
  const foreign = closed.sort((a, b) => b.area - a.area)[0];
  if (!best && foreign) {
    return { refusal: { code: 'videoForeign', args: [foreign.host] } };
  }
  if (!best) return { refusal: { code: 'noPlayingVideo' }, wait: true };
  // An ad in a frame over the player: the video itself is paused on the main page, wait for it.
  const top = pages.find((p) => p.frameId === 0);
  const page = best.frameId !== 0 && top?.paused >= best.playing * 0.8 ? top : best;
  return page.refusal ? { refusal: page.refusal } : { frameId: page.frameId };
}

// Starts taking frames. The script finds a new video by itself and ends when offscreen.js closes the connection.
export async function grabVideo(tabId, frameId) {
  const { width, height, grabBitrate } = MEDIA;
  await runOnPage({
    target: { tabId, frameIds: [frameId] },
    func: grabFrames,
    args: [MAIN, { width, height, bitrate: grabBitrate }],
  });
}

// The functions below run on the page and see nothing outside themselves except findAll.

function probeVideo() {
  const area = (el) => el.clientWidth * el.clientHeight;
  const videos = findAll('video')
    .filter((v) => v.readyState >= 2 && area(v) > 0)
    .sort((a, b) => area(b) - area(a));
  const playing = videos.find((v) => !v.paused && !v.ended);
  const paused = videos.find((v) => v.paused);
  let refusal = null;
  const video = playing ?? paused;
  if (video?.mediaKeys) refusal = { code: 'videoProtected' };
  else if (video) {
    try {
      new VideoFrame(video, { timestamp: 0 }).close();
    } catch (e) {
      refusal = e.name === 'SecurityError' ? { code: 'videoUnreadable' } : { code: 'frameUnreadable', args: [e.message] };
    }
  }
  return {
    host: location.hostname,
    playing: playing ? area(playing) : 0,
    paused: paused ? area(paused) : 0,
    refusal,
    // As in largeFrames of stretch.js: only ads are smaller.
    frames: findAll('iframe')
      .filter((f) => f.clientWidth >= 480 && f.clientHeight >= 270 && /^https?:/.test(f.src))
      .map((f) => ({ host: new URL(f.src).hostname, area: area(f) })),
  };
}

function grabFrames(main, { width, height, bitrate }) {
  const MAX_QUEUE = 8; // frames in the encoder
  const WATCH = 1000; // ms
  const PATIENCE = 3; // this many checks in a row the video plays but there are no frames
  const MAX_ERRORS = 5;
  const MISSING = 10; // this many checks in a row there is no video on the page
  globalThis.stopGrab?.(); // one grabber per tab

  const port = chrome.runtime.connect({ name: 'grab' });
  let video = null;
  let number = 0; // which video we are taking, by count
  let callback;
  let encoder = null;
  let format = ''; // the size the encoder is set up for
  let config = null; // decoder settings, Chrome gives them only with the first frame of a new size
  let keyWanted = true;
  let started = false; // the first message says that the clock is new
  let lastTimestamp = 0;
  let last = { media: 0, presented: 0 };
  let sending = new Map(); // what we know about the frames being encoded now
  let canvas = null;
  let errors = 0; // in a row, without a single finished frame
  let missing = 0; // checks without a video on the page
  let stalled = 0; // checks without new frames
  let decoded = 0;
  let mainArea = 0;
  let ticks = 0;

  const area = (v) => v.clientWidth * v.clientHeight;
  const plays = (v) => !v.paused && !v.ended && v.readyState >= 2;

  function stop() {
    clearInterval(watching);
    video?.cancelVideoFrameCallback(callback);
    if (encoder && encoder.state !== 'closed') encoder.close();
    encoder = video = canvas = null;
    port.disconnect();
    delete globalThis.stopGrab;
  }

  function refuse(code, ...args) {
    port.postMessage({ type: 'refused', reason: { code, args } });
    stop();
  }

  // On a long pause Chrome takes an idle encoder away: a new one is made with the next frame.
  function failed(e) {
    if (encoder && encoder.state !== 'closed') encoder.close();
    encoder = null;
    format = '';
    sending.clear();
    if (++errors >= MAX_ERRORS) refuse('pageEncoder', e.message);
  }

  function attach(next) {
    video?.cancelVideoFrameCallback(callback);
    video?.removeAttribute(main);
    video = next;
    video.setAttribute(main, '');
    number++;
    stalled = 0;
    callback = video.requestVideoFrameCallback(onFrame);
  }

  function onFrame(now, { expectedDisplayTime, mediaTime, presentedFrames }) {
    callback = video.requestVideoFrameCallback(onFrame);
    stalled = 0;
    decoded = video.getVideoPlaybackQuality().totalVideoFrames;
    last = { media: mediaTime, presented: presentedFrames };
    take(expectedDisplayTime);
  }

  function take(shown) {
    if (video.mediaKeys) return refuse('videoProtected');
    if (encoder?.encodeQueueSize > MAX_QUEUE) return;
    const timestamp = Math.max(lastTimestamp + 1, Math.round(shown * 1000));
    let frame;
    try {
      frame = new VideoFrame(video, { timestamp });
    } catch (e) {
      // The rest passes by itself: the player has just changed the source.
      if (e.name === 'SecurityError') refuse('videoUnreadable');
      else if (++errors >= 60) refuse('frameUnreadable', e.message);
      return;
    }
    lastTimestamp = timestamp;
    const scale = Math.min(1, width / frame.displayWidth, height / frame.displayHeight);
    const w = 2 * Math.round((frame.displayWidth * scale) / 2);
    const h = 2 * Math.round((frame.displayHeight * scale) / 2);
    const size = `${frame.displayWidth}x${frame.displayHeight}`;
    // The canvas turns high dynamic range (HDR) into the usual one, H.264 would not carry it.
    if (['pq', 'hlg'].includes(frame.colorSpace.transfer)) {
      frame.close();
      if (canvas?.width !== w || canvas.height !== h) canvas = new OffscreenCanvas(w, h);
      canvas.getContext('2d', { alpha: false }).drawImage(video, 0, 0, w, h);
      frame = new VideoFrame(canvas, { timestamp });
    }
    sending.set(timestamp, { video: number, shown, ...last, rate: video.playbackRate || 1, size });
    try {
      if (!encoder || format !== `${w}x${h}`) tune(w, h);
      encoder.encode(frame, { keyFrame: keyWanted });
      keyWanted = false;
    } catch (e) {
      failed(e);
    }
    frame.close();
  }

  function tune(w, h) {
    encoder ??= new VideoEncoder({ output: send, error: failed });
    encoder.configure({
      codec: 'avc1.640033',
      width: w,
      height: h,
      framerate: 60,
      bitrate: Math.round(Math.max(bitrate / 6, bitrate * ((w * h) / (width * height)) ** 0.75)),
      latencyMode: 'realtime',
      hardwareAcceleration: 'prefer-hardware',
      avc: { format: 'annexb' },
    });
    format = `${w}x${h}`;
    keyWanted = true;
  }

  function send(chunk, { decoderConfig } = {}) {
    const info = sending.get(chunk.timestamp);
    for (const timestamp of sending.keys()) if (timestamp <= chunk.timestamp) sending.delete(timestamp);
    if (!info) return;
    errors = 0;
    const bytes = new Uint8Array(chunk.byteLength);
    chunk.copyTo(bytes);
    const message = { type: 'frame', ...info, key: chunk.type === 'key', data: bytes.toBase64() };
    if (decoderConfig) {
      const { codec, codedWidth, codedHeight, colorSpace } = decoderConfig;
      const { primaries, transfer, matrix, fullRange } = colorSpace ?? {};
      config = { codec, codedWidth, codedHeight, colorSpace: { primaries, transfer, matrix, fullRange } };
    }
    if (message.key) message.config = config;
    if (!started) message.start = started = true;
    message.sent = performance.now();
    port.postMessage(message);
  }

  // The player could have made a new video or started an ad in a separate one. Small videos on the page,
  // such as previews of other videos, are not taken.
  function choose() {
    if (video?.isConnected && plays(video) && area(video) > 0) {
      mainArea = area(video);
      return;
    }
    const lost = !video?.isConnected;
    // Shadow trees are searched less often: on large pages that is noticeable work.
    const deep = (lost || stalled >= PATIENCE) && ticks % 3 === 0;
    const all = deep ? findAll('video') : [...document.getElementsByTagName('video')];
    const next = all
      .filter((v) => v !== video && plays(v) && area(v) > (lost ? 0 : mainArea / 2))
      .sort((a, b) => area(b) - area(a))[0];
    if (next) attach(next);
  }

  function watch() {
    ticks++;
    stalled++;
    choose();
    missing = video?.isConnected ? 0 : missing + 1;
    if (missing >= MISSING) return refuse('videoGone');
    if (!video || stalled <= PATIENCE || !plays(video)) return;
    // Frames go on, but Chrome does not report them. A slow slide show has no frames at all.
    if (video.getVideoPlaybackQuality().totalVideoFrames > decoded + 30) refuse('noFrames');
  }

  port.onMessage.addListener((m) => {
    if (m.type !== 'needKey') return;
    keyWanted = true;
    // There are no new frames on pause, repeat the one on the screen.
    setTimeout(() => {
      if (keyWanted && video?.readyState >= 2) take(performance.now());
    }, 200);
  });
  port.onDisconnect.addListener(stop);
  globalThis.stopGrab = stop;
  const watching = setInterval(watch, WATCH);

  for (const el of findAll(`[${main}]`)) el.removeAttribute(main);
  const first = findAll('video')
    .filter((v) => v.readyState >= 2 && area(v) > 0)
    .sort((a, b) => plays(b) - plays(a) || area(b) - area(a))[0];
  if (!first) return refuse('noPlayingVideo');
  mainArea = area(first);
  attach(first);
}
