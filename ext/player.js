// Follows pause and play in the player on the page, so that the TV repeats them at once.
import { runOnPage, MAIN, MARK, PAUSED } from './stretch.js';

// The script reports to offscreen.js and ends when that closes the connection.
export async function followPlayer(tabId, frameId) {
  await runOnPage({ target: { tabId, frameIds: [frameId] }, func: follow, args: [[MAIN, MARK], PAUSED] });
}

// Runs on the page and sees nothing outside itself except findAll.
function follow(shown, paused) {
  const CLICKED = 300; // ms, how long to wait after a pause if the user has just clicked on the page
  const SILENT = 1500; // ms, the same without a click: a media key, or perhaps an ad or a change of video
  const SETTLE = 1000; // ms after a pause made by the extension: the site may turn the video back on by itself
  globalThis.stopFollow?.();

  const port = chrome.runtime.connect({ name: 'player' });
  const selector = shown.map((name) => `video[${name}]`).join();
  const events = { pause: onPause, play: onPlay, seeking: onSeeking };
  const area = (v) => v.clientWidth * v.clientHeight;
  let video = null;
  let reported = false; // the pause was reported
  let soughtAt = -Infinity;
  let heldAt = -Infinity; // when the extension paused or rewound the video
  let holding = false; // this pause was made by onPlay
  let source = '';
  let timer;
  let ticks = 0;

  function onSeeking() {
    soughtAt = performance.now();
    if (video.hasAttribute(paused)) heldAt = soughtAt;
  }

  // A pause made by the extension is given away by the paused mark.
  function onPause() {
    if (video.hasAttribute(paused)) {
      if (!holding) heldAt = performance.now();
      holding = false;
      return;
    }
    source = video.currentSrc;
    wait(navigator.userActivation.isActive ? CLICKED : SILENT);
  }

  function wait(delay) {
    clearTimeout(timer);
    timer = setTimeout(() => check(delay), delay);
  }

  function check(delay) {
    if (!video?.isConnected || !video.paused || video.ended || video.hasAttribute(paused)) return;
    if (video.currentSrc !== source) return; // a change of video or quality
    if (video.duration - video.currentTime < 0.5) return; // the end of the video
    // The slider is still being dragged, the player pauses for that time by itself. Or the video is buffering.
    if (video.readyState < 2 || video.seeking || performance.now() - soughtAt < delay) return wait(delay);
    const ad = [...document.getElementsByTagName('video')].some(
      (v) => v !== video && !v.paused && !v.ended && area(v) > area(video) / 2,
    );
    if (ad) return;
    reported = true;
    port.postMessage({ playing: false });
  }

  // While the TV is not ready the page is held: otherwise the start would pass it by.
  function onPlay() {
    clearTimeout(timer);
    const held = video.hasAttribute(paused);
    if (held) {
      holding = true;
      video.pause();
      if (performance.now() - heldAt < SETTLE && !navigator.userActivation.isActive) return;
    }
    if (held || reported) port.postMessage({ playing: true });
    reported = false;
  }

  function attach(next) {
    for (const [name, handler] of Object.entries(events)) {
      video?.removeEventListener(name, handler);
      next?.addEventListener(name, handler);
    }
    clearTimeout(timer);
    video = next;
    if (reported && video && !video.paused) onPlay();
  }

  // The player could have made a new video. Shadow trees are searched less often.
  function find() {
    if (video?.isConnected && video.matches(selector)) return;
    const next = document.querySelector(selector) ?? (ticks++ % 3 === 0 ? findAll(selector)[0] : null);
    if (next && next !== video) attach(next);
  }

  function stop() {
    clearInterval(finding);
    attach(null);
    port.disconnect();
    delete globalThis.stopFollow;
  }

  const finding = setInterval(find, 1000);
  port.onDisconnect.addListener(stop);
  globalThis.stopFollow = stop;
  find();
}
