// Runs the show: the icon, tab capture, the helper, stretching the video.
import { HOST, MEDIA } from './config.js';
import { stretchVideo, restoreVideo, videoArea, pauseVideo, resumeVideo, moveVideo } from './stretch.js';
import { findGrab, grabVideo } from './grab.js';
import { followPlayer } from './player.js';
import { watchSites, askAccess, findSite, hostOf, isYouTube } from './site.js';
import { savedTV, updateTV } from './tv.js';
import { t, explain } from './text.js';

const OFFSCREEN_URL = 'offscreen.html';
const AREA_INTERVAL = 1000; // ms, how often to check where the video is: the window can be resized
const TV_DELAY = 5; // s, how far the TV is behind the tab
const OFF_DELAY = 30; // s, how long the helper takes to notice that the TV was turned off
const CAPTURE_ZOOM = 1.5; // how much larger the video is captured than it is sent: otherwise fine details are blurred
const MAX_TAB_ZOOM = 2; // no point in capturing larger: on a MacBook screen one CSS pixel is two screen pixels
const MAX_CAPTURE = 4096; // pixels per side
const MAX_CAPTURE_AREA = 2880 * 1620; // pixels: Chrome cannot deliver more than this 60 times a second
const STOP_TIMEOUT = 5000; // ms, how long to wait for the helper to stop the TV
const PAGE_CHANGE = 10_000; // ms, how long to wait for a video if the page changed during the show

// Ways to show, in order: when one does not work out, the next one starts by itself. start gets the show
// and returns the reason if the way does not fit. All of them except Stream send encoded frames to the helper.
// name goes to the log, label is what the user sees.
const SITE = { name: 'Stream', label: t('modeStream'), start: startSite };
const VIDEO = { name: 'Video', label: t('modeVideo'), start: startVideo };
const TAB = { name: 'Tab', label: t('modeTab'), start: startTab };
const MODES = [SITE, VIDEO, TAB];

// The current show: { tab, tabId, tv, modes, mode, why, helper, started, offscreen, ready, connecting, framesReady,
// areaTimer, live, quality, place, away, paused, pagePaused, resumedAt,
// lost, searching, quiet, stopped }
let cast = null;
let stopping = null;
let shown = null; // what the icon shows: { state, title }
let drawing = Promise.resolve(); // icon images are changed one at a time, otherwise an old one can land on top of a new one
// A crash of the service worker can leave a stretched video and a capture behind.
const recovered = recover();

// The hint about an added site lives until the page is reloaded or a show starts.
watchSites(async (hint) => {
  await recovered;
  if (!hint && shown.state !== 'access') return;
  if (!cast && !stopping) showState(hint ? 'access' : 'idle', hint);
});

chrome.action.onClicked.addListener((tab) => {
  if (stopping) return;
  if (cast?.paused) resume(cast);
  else if (cast) stop({ clicked: true });
  else start(tab);
});

chrome.tabs.onRemoved.addListener((tabId) => {
  if (cast?.tabId === tabId) stop();
});

async function start(tab) {
  const current = { tab, tabId: tab.id, modes: MODES.filter((m) => m !== SITE || !isYouTube(hostOf(tab))) };
  cast = current;
  showState('connecting', t('preparing'));
  try {
    // Before any wait, otherwise Chrome does not show the request. Capture is still allowed after the answer.
    await askAccess(tab);
    if (cast !== current) return;
    current.tv = await savedTV();
    if (cast !== current) return;
    if (!current.tv) {
      cast = null;
      showState('idle');
      return chrome.runtime.openOptionsPage();
    }
    // The id lives for a few seconds, so capture comes before everything else.
    const streamId = await chrome.tabCapture.getMediaStreamId({ targetTabId: tab.id });
    await recovered;
    if (cast !== current) return;
    current.offscreen = await openOffscreen();
    if (cast !== current) return closeOffscreen();
    current.offscreen.onMessage.addListener((m) => onOffscreenMessage(current, m));
    current.offscreen.onDisconnect.addListener(() => fail(current, t('captureBroke')));
    current.offscreen.postMessage({ type: 'capture', streamId, media: { ...MEDIA, ...captureSize(tab) } });

    current.helper = chrome.runtime.connectNative(HOST);
    current.helper.onMessage.addListener((m) => onHelperMessage(current, m));
    current.helper.onDisconnect.addListener(() => {
      const reason = chrome.runtime.lastError?.message;
      current.stopped?.();
      fail(current, [t('helperGone'), reason].filter(Boolean).join(': '));
    });
    await chrome.storage.session.set({ castTabId: tab.id });
    await nextMode(current);
  } catch (e) {
    fail(current, e.message);
  }
}

// Capture size: the proportions of the tab, so that Chrome adds no bars, and the video in it larger than the frame.
// It cannot change on the fly, so it is computed before the video is stretched, from the size of the tab.
function captureSize({ width = 1920, height = 1080 }) {
  const videoWidth = Math.min(width, (height * 16) / 9); // as in the CSS of stretch.js
  const zoom = Math.min(
    (MEDIA.width * CAPTURE_ZOOM) / videoWidth,
    MAX_TAB_ZOOM,
    MAX_CAPTURE / width,
    MAX_CAPTURE / height,
    Math.sqrt(MAX_CAPTURE_AREA / (width * height)),
  );
  const even = (size) => 2 * Math.round((size * zoom) / 2);
  return { captureWidth: even(width), captureHeight: even(height) };
}

// Starts the next way to show. The tab is already captured, so no second click is needed.
async function nextMode(current) {
  for (;;) {
    current.mode = current.modes[current.modes.indexOf(current.mode) + 1];
    if (!current.mode) throw new Error(current.why);
    note(current, `mode ${current.mode.name}, site ${hostOf(current.tab) || 'not open'}`);
    const refusal = await current.mode.start(current);
    if (cast !== current || !refusal) return;
    note(current, `${current.mode.name} does not fit: ${refusal}`);
    addReason(current, refusal);
  }
}

// Why the current way did not fit, for the tooltip of the icon.
function addReason(current, text) {
  current.why = [current.why, t('modeRefused', current.mode.label, text)].filter(Boolean).join('; ');
}

// A line for the helper's log. The helper keeps full addresses out of it.
function note(current, text) {
  console.log(text);
  current.helper.postMessage({ type: 'note', text });
}

function startHelper(current, site) {
  current.started = true;
  current.helper.postMessage({ type: 'start', tv: current.tv, site });
}

// Stream: the TV gets the original video of the site, the tab only waits in reserve. The video on the page
// is paused, a live one plays on.
async function startSite(current) {
  const { site, reason, found } = await findSite(current.tab).catch((e) => ({ reason: e.message }));
  if (cast !== current) return;
  if (found) note(current, `found on the page: ${found}`);
  if (reason) return reason;
  current.place = site.place;
  current.live = site.duration === 0;
  // Let a live video on the page play: it can be returned to at once.
  if (!current.live) await pauseVideo(current.tabId, 0);
  if (cast !== current) return restoreVideo(current.tabId);
  keepAwake(current);
  startHelper(current, site);
  current.away = true;
}

// After Stream the page is paused where it was. Moves the video to where the TV is.
// Without this the show is worse but possible.
async function returnToPage(current) {
  if (!current.away) return;
  current.away = false;
  const warn = (e) => console.warn('Video on the page:', e.message);
  await resumeVideo(current.tabId).catch(warn);
  await moveVideo(current.tabId, current.live ? null : current.place, true).catch(warn);
}

// Video: takes frames from the video on the page itself, does not touch the tab.
async function startVideo(current) {
  keepAwake(current);
  await returnToPage(current);
  if (cast !== current) return;
  const refusal = await openGrab(current);
  if (cast !== current || refusal) return refusal?.text;
  if (!current.started) startHelper(current);
  current.framesReady = true;
  encode(current);
}

// Starts taking frames on the page. Returns { text, wait } if that failed.
async function openGrab(current) {
  try {
    const { frameId, refusal, wait } = await findGrab(current.tabId);
    if (cast !== current) return;
    if (refusal) return { text: explain(refusal), wait };
    await grabVideo(current.tabId, frameId);
    await followPlayer(current.tabId, frameId);
  } catch (e) {
    return { text: t('pageClosed', e.message) };
  }
}

// Taking frames broke off during the show. If the page changed, a video may be found on it again.
async function leaveVideo(current, { text, left }) {
  if (current.mode !== VIDEO || current.searching) return;
  if (current.paused) {
    current.lost = { text, left }; // dealt with when the show is resumed
    return;
  }
  if (left) {
    current.searching = true;
    const refusal = await searchVideo(current);
    current.searching = false;
    if (cast !== current) return;
    if (!refusal) return note(current, 'the page changed, the video was found again');
    text = `${text}, ${refusal.text}`;
  }
  note(current, `${VIDEO.name} stopped: ${text}`);
  addReason(current, text);
  await nextMode(current);
}

async function searchVideo(current) {
  const deadline = Date.now() + PAGE_CHANGE;
  for (;;) {
    const refusal = await openGrab(current);
    if (cast !== current || !refusal?.wait || Date.now() > deadline) return refusal;
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
}

// Tab: stretches the video, captures the tab and encodes it again.
async function startTab(current) {
  keepAwake(current);
  if (!current.started) startHelper(current);
  await returnToPage(current);
  if (cast !== current) return;
  const frameId = await stretchVideo(current.tabId);
  // The show could have been stopped while the video was being looked for.
  if (cast !== current) return restoreVideo(current.tabId);
  await sendArea(current);
  if (cast !== current) return restoreVideo(current.tabId);
  current.offscreen.postMessage({ type: 'tab' });
  if (frameId !== undefined) {
    followPlayer(current.tabId, frameId).catch((e) => console.warn('Pause on the page:', e.message));
  }
  current.areaTimer = setInterval(() => sendArea(current), AREA_INTERVAL);
  current.framesReady = true;
  encode(current);
}

// Encoding starts when both the helper and the page are ready.
function encode(current) {
  if (current.connecting && current.framesReady) current.offscreen.postMessage({ type: 'encode', ...current.ready });
}

// Stream does not need the screen, but a tab cannot be captured with the screen off.
function keepAwake(current) {
  chrome.power.requestKeepAwake(current.mode === SITE || current.paused ? 'system' : 'display');
}

// Tells the encoder which part of the tab to cut out.
async function sendArea(current) {
  const area = await videoArea(current.tabId);
  if (cast === current) current.offscreen.postMessage({ type: 'area', area });
}

// The helper answers with the state resumed, then the video on the page goes on too.
function resume(current) {
  showState('connecting', t('resuming'));
  current.helper.postMessage({ type: 'resume' });
}

// The user pressed pause or play in the player on the page. If the TV does not accept the pause,
// it just plays out what it has already received.
function onPlayer(current, playing) {
  current.pagePaused = !playing;
  if (playing && current.paused) resume(current);
  else if (playing) current.helper.postMessage({ type: 'resume' }); // cancels a pause the TV has not accepted yet
  if (!playing && !current.paused) current.helper.postMessage({ type: 'pause' });
}

// Pause: the tab stays captured, the Mac is silent. asked: the page asked for it, not the remote.
async function pause(current, { text, asked }) {
  showState('paused', text ? t('pausedBecause', text) : t('paused'));
  // Comes again if resuming failed: the page is already paused and rewound.
  if (current.paused) return;
  current.paused = true;
  keepAwake(current); // the screen may go dark, the Mac must not fall asleep
  if (current.mode === SITE) return;
  // Right after the last pause there is no point in rewinding past its place.
  const played = (Date.now() - (current.resumedAt ?? 0)) / 1000;
  const released = asked && !current.pagePaused; // the user has already changed their mind
  await pauseVideo(current.tabId, Math.min(TV_DELAY, played), asked);
  if (released) resume(current);
}

async function unpause(current) {
  current.paused = current.pagePaused = false;
  current.resumedAt = Date.now();
  keepAwake(current);
  showState('connecting', t('resuming'));
  if (current.mode !== SITE) await resumeVideo(current.tabId);
  const { lost } = current;
  current.lost = null;
  if (lost) await leaveVideo(current, lost);
}

// The helper checked the stream. A live one could look like a recording, then the page was paused for nothing.
async function openSite(current, m) {
  showState('connecting', t('opening', m.quality));
  current.quality = m.quality;
  if (m.live && !current.live) await resumeVideo(current.tabId);
  current.live = Boolean(m.live);
}

// The stream of the site did not start or broke off.
function leaveSite(current, text) {
  console.warn('Stream stopped:', text);
  showState('connecting', t('streamFailed', text));
  addReason(current, text);
  current.paused = false;
  return nextMode(current);
}

function playingTitle(current, position = '') {
  const details = current.mode === SITE ? `, ${current.quality}` : current.why ? ` (${current.why})` : '';
  return t('playing', position, current.mode.label + details);
}

function onHelperMessage(current, m) {
  // Helper 0.3 sent ready-made text.
  const text = m.reasons?.map(explain).join(': ') || m.text;
  if (m.type === 'tv') updateTV(m.tv).catch((e) => console.warn('TV not saved:', e.message));
  if (m.type === 'ready') current.ready = { port: m.port, token: m.token };
  if (m.type === 'needKey') current.offscreen.postMessage({ type: 'needKey' });
  if (m.type !== 'status') return;
  if (['stopped', 'error', 'off', 'ended'].includes(m.state)) current.stopped?.();
  if (cast !== current) return;
  if (current.mode === SITE && m.place) current.place = m.place;
  switch (m.state) {
    case 'waking':
    case 'waiting':
      showState('connecting', t(m.state));
      break;
    case 'connecting':
      showState('connecting', t('connecting'));
      current.connecting = true;
      encode(current);
      break;
    case 'opening':
      openSite(current, m).catch((e) => console.warn('Video on the page:', e.message));
      break;
    case 'fallback':
      leaveSite(current, text).catch((e) => fail(current, e.message));
      break;
    case 'playing':
      showState('playing', playingTitle(current, m.position));
      break;
    case 'paused':
      pause(current, { text, asked: m.asked }).catch((e) => console.warn('Pause on the page:', e.message));
      break;
    case 'resumed':
      unpause(current).catch((e) => console.warn('Video on the page:', e.message));
      break;
    case 'stopped':
      stop();
      break;
    case 'off':
      current.quiet = true;
      stop();
      showState('idle', t('endedOff'));
      break;
    case 'ended':
      current.quiet = true;
      current.place = Number.MAX_SAFE_INTEGER; // moveVideo stops just before the end
      stop();
      showState('idle', t('endedVideo'));
      break;
    case 'error':
      fail(current, text);
  }
}

function onOffscreenMessage(current, m) {
  if (cast !== current) return;
  if (m.type === 'stats') current.helper?.postMessage(m);
  if (m.type === 'player') onPlayer(current, m.playing);
  if (m.type === 'lost') leaveVideo(current, { text: explain(m.reason), left: m.left }).catch((e) => fail(current, e.message));
  if (m.type === 'ended') stop();
  if (m.type === 'error') fail(current, explain(m.reason));
}

function fail(current, text) {
  if (cast !== current) return;
  console.error('Show stopped:', text);
  stop({ errorText: text });
}

// Puts everything back. An error text stays on the icon.
// clicked: the user ended the show, then after Stream the video on the page plays on.
function stop({ errorText, clicked = false } = {}) {
  const current = cast;
  if (!current) return;
  cast = null;
  stopping = cleanUp(current, clicked).finally(() => {
    stopping = null;
  });
  if (errorText) showState('error', t('error', errorText));
  else showState('idle');
}

async function cleanUp(current, clicked) {
  clearInterval(current.areaTimer);
  const tvStopped = current.helper && stopHelper(current);
  // Every step runs, even if the one before it failed.
  const steps = [
    () => chrome.power.releaseKeepAwake(),
    // Before the sound comes back, otherwise the Mac starts playing by itself.
    () => current.quiet && pauseVideo(current.tabId, TV_DELAY + OFF_DELAY),
    () => {
      if (current.mode !== SITE || current.live) return;
      // Do not wait for the video to load from the new place.
      moveVideo(current.tabId, current.place, clicked).catch((e) => console.warn('Video on the page:', e.message));
    },
    () => closeOffscreen(),
    () => restoreVideo(current.tabId),
    () => chrome.storage.session.remove('castTabId'),
    () => tvStopped, // if we disconnect at once, Chrome kills the helper before it stops the TV
    () => current.helper?.disconnect(),
  ];
  for (const step of steps) {
    try {
      await step();
    } catch (e) {
      console.error('Stopping the show:', e.message);
    }
  }
}

// Waits for the helper to stop the TV.
function stopHelper(current) {
  return new Promise((resolve) => {
    current.stopped = resolve;
    setTimeout(resolve, STOP_TIMEOUT);
    try {
      current.helper.postMessage({ type: 'stop' });
    } catch {
      resolve(); // the helper has already quit
    }
  });
}

async function openOffscreen() {
  await chrome.offscreen.createDocument({
    url: OFFSCREEN_URL,
    reasons: ['USER_MEDIA'],
    justification: 'Capturing the tab with sound to show it on a TV',
  });
  // The connection is opened from here: if the service worker listened itself, frames from the page would reach it too.
  return chrome.runtime.connect({ name: 'background' });
}

async function closeOffscreen() {
  if (await chrome.offscreen.hasDocument()) await chrome.offscreen.closeDocument();
}

async function recover() {
  const { castTabId, shown: before } = await chrome.storage.session.get(['castTabId', 'shown']);
  // The show did not survive the restart, but a hint or an error is still needed. After Chrome starts there is no record.
  const kept = ['idle', 'access', 'error'].includes(before?.state);
  if (!shown) showState(kept ? before.state : 'idle', kept ? before.title : '');
  await closeOffscreen();
  if (castTabId === undefined) return;
  await restoreVideo(castTabId);
  await chrome.storage.session.remove('castTabId');
}

// state is the name of an image in icons/.
function showState(state, title) {
  title ||= t('idleTitle');
  if (shown?.state !== state) {
    const path = Object.fromEntries([16, 32, 48, 128].map((size) => [size, `/icons/${state}-${size}.png`]));
    drawing = drawing
      .then(() => chrome.action.setIcon({ path }))
      .catch((e) => console.warn('Icon not changed:', e.message));
  }
  shown = { state, title };
  chrome.action.setTitle({ title });
  chrome.storage.session.set({ shown });
}
