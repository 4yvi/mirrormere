// Puts the main video of the page into the largest 16:9 rectangle inside the tab
// and puts it back. The video is moved to the top layer (popover), so the styles
// and wrappers of the player do not get in its way.

export const MARK = 'data-mirrormere';
export const PAUSED = 'data-mirrormere-paused'; // we paused this video
export const MAIN = 'data-mirrormere-main'; // this video is shown as the site's stream or has frames taken from it
const DEEP = 'data-mirrormere-deep'; // on html: the stretched video is in a shadow tree
const CSS = `[${MARK}] {
  display: block !important; visibility: visible !important; opacity: 1 !important;
  position: fixed !important; inset: 0 !important; margin: auto !important; padding: 0 !important; border: 0 !important;
  width: min(100vw, 100vh * 16 / 9) !important; height: min(100vh, 100vw * 9 / 16) !important;
  min-width: 0 !important; min-height: 0 !important; max-width: none !important; max-height: none !important;
  transform: none !important; filter: none !important; clip-path: none !important; border-radius: 0 !important;
  object-fit: contain !important; background: #000 !important;
}
[${MARK}]::backdrop { background: #000 !important; }
html:has([${MARK}]) { overflow: hidden !important; }`;

// Runs a function on the page. Puts findAll there first; no need to wait, functions run
// in order. It cannot be loaded as a file: the second function would run while Chrome is still reading it.
export function runOnPage({ target, injectImmediately, ...rest }, done) {
  const search = { target, injectImmediately, func: addFindAll };
  chrome.scripting.executeScript(search, () => void chrome.runtime.lastError); // the second call will report the same
  return chrome.scripting.executeScript({ target, injectImmediately, ...rest }, done);
}

// Returns the id of the frame with the stretched video, if it was found.
export async function stretchVideo(tabId) {
  try {
    const found = await runOnPage({ target: { tabId, allFrames: true }, func: largestVideoArea });
    const best = found.filter((f) => f.result > 0).sort((a, b) => b.result - a.result)[0];
    if (!best) return;
    await chrome.scripting.insertCSS({ target: { tabId, allFrames: true }, css: CSS, origin: 'USER' });
    await runOnPage({
      target: { tabId, frameIds: [best.frameId] },
      func: raiseLargestVideo,
      args: [MARK, DEEP],
    });
    return best.frameId;
  } catch (e) {
    // Scripts are not allowed on browser pages: then the tab is shown as it is.
    console.warn('Video not stretched:', e.message);
  }
}

// The size of the page's window, the place of the stretched video in it and the video's own size for the summary.
// rect is null if the video is not stretched (not found, the page changed): then the whole tab
// is taken. null instead of the whole answer: no access to the page.
export async function videoArea(tabId) {
  try {
    const [top] = await runOnPage({ target: { tabId }, func: raisedArea, args: [MARK, DEEP] });
    return top.result;
  } catch {
    return null;
  }
}

// Pauses everything that plays. Rewinds a recording by rewind seconds: that much the TV
// has not shown yet. stopped: the user has already paused the shown video, it has to be rewound too.
export async function pauseVideo(tabId, rewind, stopped = false) {
  await runOnPage({
    target: { tabId, allFrames: true },
    func: pausePlaying,
    args: [PAUSED, rewind, stopped ? [MARK, MAIN] : []],
  });
}

export async function resumeVideo(tabId) {
  await runOnPage({ target: { tabId, allFrames: true }, func: playPaused, args: [PAUSED, [MARK, MAIN]] });
}

// The largest playing video of the tab: what the player shows and from where. null if there is none.
export async function playingVideo(tabId) {
  const found = await runOnPage({
    target: { tabId, allFrames: true },
    func: describeVideo,
    args: [MAIN],
  });
  const best = found.filter((f) => f.result).sort((a, b) => b.result.area - a.result.area)[0];
  return best ? { ...best.result, frameId: best.frameId } : null;
}

// Gives done the site the player comes from: the largest frame we have no access to.
// null if the page has its own video. Not a promise: after one Chrome would not show the access request.
export function findPlayerFrame(tabId, done) {
  const target = { tabId, allFrames: true };
  runOnPage({ target, func: largeFrames, injectImmediately: true }, (found) => {
    void chrome.runtime.lastError; // no access to a browser page
    const pages = (found ?? []).map((f) => f.result).filter(Boolean);
    const open = new Set(pages.map((p) => p.host));
    const closed = pages.flatMap((p) => p.frames).filter((f) => !open.has(f.host));
    const largest = closed.sort((a, b) => b.area - a.area)[0];
    done(pages.some((p) => p.video) ? null : (largest?.host ?? null));
  });
}

// Moves the video that was shown as a stream to place (null: leave it) and plays it if needed.
// Waits until it plays: only a playing video can be stretched.
export async function moveVideo(tabId, place, play) {
  await runOnPage({
    target: { tabId, allFrames: true },
    func: moveMain,
    args: [MAIN, place, play],
  });
}

export async function restoreVideo(tabId) {
  try {
    await runOnPage({ target: { tabId, allFrames: true }, func: lowerAll, args: [MARK, PAUSED, MAIN, DEEP] });
    await chrome.scripting.removeCSS({ target: { tabId, allFrames: true }, css: CSS, origin: 'USER' });
  } catch {
    // The tab was closed or went to another site: there is nothing to put back.
  }
}

// The functions below run on the page and see nothing outside themselves except findAll.

// Search including shadow trees: some players (Video.js 10) hide the video there,
// and an ordinary querySelector does not see it. The page itself cannot see findAll.
function addFindAll() {
  globalThis.findAll ??= (selector, root = document) => {
    const found = [...root.querySelectorAll(selector)];
    for (const el of root.querySelectorAll('*')) {
      let inner = el.shadowRoot;
      try {
        inner ??= chrome.dom.openOrClosedShadowRoot(el);
      } catch {
        // not an HTML element, for example a part of an SVG
      }
      if (inner) found.push(...findAll(selector, inner));
    }
    return found;
  };
}

function largestVideoArea() {
  return Math.max(
    0,
    ...findAll('video')
      .filter((v) => !v.paused && !v.ended && v.readyState >= 2)
      .map((v) => v.clientWidth * v.clientHeight),
  );
}

function raiseLargestVideo(mark, deep) {
  const video = findAll('video')
    .filter((v) => !v.paused && !v.ended && v.readyState >= 2)
    .sort((a, b) => b.clientWidth * b.clientHeight - a.clientWidth * a.clientHeight)[0];
  // Frames of the same site that hold the video are stretched together with it.
  for (let el = video, win = window; el; el = win.frameElement, win = win.parent) {
    if (el.hasAttribute('popover')) return;
    el.setAttribute(mark, '');
    el.setAttribute('popover', 'manual');
    if (el.getRootNode() !== el.ownerDocument) el.ownerDocument.documentElement.setAttribute(deep, '');
    el.showPopover();
  }
}

// Called once a second, so it searches shadow trees only if the stretched video is in one.
function raisedArea(mark, deep) {
  const first = (selector, doc) =>
    doc.querySelector(selector) ?? (doc.documentElement.hasAttribute(deep) ? findAll(selector, doc)[0] : undefined);
  const page = { pageWidth: innerWidth, pageHeight: innerHeight, rect: null, video: 'none' };
  let el = first(`[${mark}]:popover-open`, document);
  if (!el) return page;
  const { x, y, width, height } = el.getBoundingClientRect();
  page.rect = { x, y, width, height };
  while (el?.contentDocument) el = first(`[${mark}]`, el.contentDocument);
  if (el?.videoWidth) page.video = `${el.videoWidth}x${el.videoHeight}`;
  return page;
}

function pausePlaying(paused, rewind, stopped) {
  const LIVE = 1e6; // s, live videos have an infinite or very large duration
  for (const v of findAll('video')) {
    const ours = stopped.some((name) => v.hasAttribute(name)) && !v.hasAttribute(paused);
    if (v.ended || (v.paused && !ours)) continue;
    v.setAttribute(paused, '');
    v.pause();
    if (v.duration < LIVE) v.currentTime = Math.max(0, v.currentTime - rewind);
  }
}

function playPaused(paused, shown) {
  const ours = findAll(`video[${paused}]`);
  // The user could have paused on the page before the remote: then play what we show.
  for (const v of ours.length ? ours : findAll(shown.map((name) => `video[${name}]`).join())) {
    v.removeAttribute(paused);
    v.play().catch((e) => console.warn('Mirrormere: the video did not resume:', e.message));
  }
}

function describeVideo(main) {
  const LIVE = 1e6; // as in pausePlaying
  const video = findAll('video')
    .filter((v) => !v.paused && !v.ended && v.readyState >= 2 && v.clientWidth * v.clientHeight > 0)
    .sort((a, b) => b.clientWidth * b.clientHeight - a.clientWidth * a.clientHeight)[0];
  if (!video) return null;
  for (const el of findAll(`[${main}]`)) el.removeAttribute(main);
  video.setAttribute(main, '');
  return {
    area: video.clientWidth * video.clientHeight,
    src: video.currentSrc,
    width: video.videoWidth,
    height: video.videoHeight,
    place: video.currentTime,
    duration: video.duration < LIVE ? video.duration : 0,
    drm: Boolean(video.mediaKeys),
    languages: [...navigator.languages],
    requests: performance
      .getEntriesByType('resource')
      .filter((r) => /\.(m3u8|mpd|ts|m4s|m4v|m4a|mp4|aac|cmfv|cmfa)(\?|$)/i.test(r.name))
      .slice(-200)
      .map((r) => ({ url: r.name, time: performance.timeOrigin + r.startTime })),
  };
}

function largeFrames() {
  // A player is at least 480x270. Ads are lower or narrower: 300x250, 336x280, 970x250, 300x600.
  const large = (el) => el.clientWidth >= 480 && el.clientHeight >= 270;
  return {
    host: location.hostname,
    video: findAll('video').some((v) => v.clientWidth > 0),
    frames: findAll('iframe')
      .filter((f) => large(f) && /^https?:/.test(f.src))
      .map((f) => ({ host: new URL(f.src).hostname, area: f.clientWidth * f.clientHeight })),
  };
}

async function moveMain(main, place, play) {
  const video = findAll(`video[${main}]`)[0];
  if (!video) return;
  if (place !== null) {
    // Not to the very end: the page may start the next episode.
    const target = Math.max(0, Math.min(place, video.duration - 1));
    if (Math.abs(video.currentTime - target) > 1) video.currentTime = target;
  }
  if (!play) return;
  video.play().catch((e) => console.warn('Mirrormere: the video did not resume:', e.message));
  const deadline = Date.now() + 8000;
  while (Date.now() < deadline && (video.paused || video.seeking || video.readyState < 3)) {
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
}

function lowerAll(mark, paused, main, deep) {
  document.documentElement.removeAttribute(deep);
  for (const name of [paused, main]) {
    for (const el of findAll(`[${name}]`)) el.removeAttribute(name);
  }
  for (const el of findAll(`[${mark}]`)) {
    el.removeAttribute('popover'); // also removes it from the top layer
    el.removeAttribute(mark);
  }
}
