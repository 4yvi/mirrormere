// Looks for the original video stream on the page. Works only on sites the user has added.
// Playlist addresses come from two places: requests to the added sites (webRequest, only
// watching) and the list of requests the page itself keeps. The second needs no access to video servers,
// but has no requests from a Worker, so for Twitch the playlist server is added too.

import { playingVideo, findPlayerFrame } from './stretch.js';
import { t } from './text.js';

const MENU_ID = 'add-site';
const TWITCH = ['*://*.twitch.tv/*', '*://*.ttvnw.net/*'];
// This permission is requested together with the first site, alarms themselves are not used. When the service worker
// starts, chrome.alarms shows at once that there are sites: the request listener has to be set before any wait,
// and without a single site Chrome answers it with an error. webRequest itself will not do: granted
// on the fly, it shows no requests until the extension is reloaded.
const MARK_PERMISSION = 'alarms';
const LIVE_WAIT = 8000; // ms, in this time a live player reads the playlist again
const KEEP_PLAYLISTS = 20;
const KEEP_SEGMENTS = 20;
const PAGE_CHANGE_SLACK = 1000; // ms, a new video may start loading a little before the address changes

// What was found, by tab: { path, since, playlists, segments, dash }. The service worker falls asleep,
// so a copy is kept in chrome.storage.session.
const seen = new Map();
const loaded = chrome.storage.session.get(null).then((all) => {
  for (const [key, value] of Object.entries(all)) {
    if (key.startsWith('seen')) seen.set(Number(key.slice(4)), value);
  }
});

// onHint shows a hint on the icon, an empty text removes it.
export function watchSites(onHint) {
  const onResponse = async (details) => {
    await loaded;
    if (details.type === 'main_frame' && details.tabId >= 0) onHint('');
    note(details);
  };
  watchRequests(onResponse);
  chrome.runtime.onInstalled.addListener(() => {
    chrome.contextMenus.create({ id: MENU_ID, title: t('menuThisSite'), contexts: ['action'] });
  });
  chrome.contextMenus.onClicked.addListener((info, tab) => {
    addSite(info.menuItemId, tab).then(onHint, (e) => onHint(t('siteNotAdded', e.message)));
  });
  const update = () => keepRequests().catch((e) => console.warn('List of requests:', e.message));
  chrome.runtime.onInstalled.addListener(update);
  chrome.permissions.onAdded.addListener(() => {
    watchRequests(onResponse);
    update();
  });
  chrome.permissions.onRemoved.addListener(async () => {
    update();
    const { origins = [] } = await chrome.permissions.getAll();
    if (origins.length > 0) return;
    // Otherwise the listener would count as already set after access is granted again.
    chrome.webRequest.onResponseStarted.removeListener(onResponse);
    chrome.permissions.remove({ permissions: [MARK_PERMISSION] });
  });
  // A move inside the site without a reload.
  chrome.tabs.onUpdated.addListener(async (tabId, change) => {
    if (!change.url) return;
    const now = Date.now();
    await loaded;
    const { origin, pathname } = new URL(change.url);
    const state = seen.get(tabId) ?? emptyState();
    if (state.path === origin + pathname) return;
    const since = state.path === undefined ? state.since : now - PAGE_CHANGE_SLACK;
    save(tabId, {
      path: origin + pathname,
      since,
      playlists: state.playlists.filter((p) => p.time >= since),
      segments: state.segments.filter((s) => s.time >= since),
      dash: state.dash && since === state.since,
    });
  });
  chrome.tabs.onRemoved.addListener(async (tabId) => {
    await loaded;
    if (seen.delete(tabId)) chrome.storage.session.remove(`seen${tabId}`);
  });
}

// Watches requests of the added sites. Chrome does not report requests of the others.
function watchRequests(onResponse) {
  const event = chrome.webRequest.onResponseStarted;
  if (!chrome[MARK_PERMISSION] || event.hasListener(onResponse)) return;
  const types = ['main_frame', 'sub_frame', 'xmlhttprequest', 'media', 'other'];
  event.addListener(onResponse, { urls: ['*://*/*'], types }, ['responseHeaders']);
}

function emptyState() {
  return { since: 0, playlists: [], segments: [], dash: false };
}

function save(tabId, state) {
  seen.set(tabId, state);
  chrome.storage.session.set({ [`seen${tabId}`]: state });
}

function note({ tabId, frameId, type, url, timeStamp, statusCode, responseHeaders }) {
  if (tabId < 0) return;
  const state = seen.get(tabId) ?? emptyState();
  if (type === 'main_frame') {
    const { origin, pathname } = new URL(url);
    return save(tabId, { ...emptyState(), path: origin + pathname, since: timeStamp });
  }
  if (type === 'sub_frame') {
    state.playlists = state.playlists.filter((p) => p.frameId !== frameId);
    state.segments = state.segments.filter((s) => s.frameId !== frameId);
    return save(tabId, state);
  }
  if (statusCode >= 400) return;
  const mime = responseHeaders?.find((h) => h.name.toLowerCase() === 'content-type')?.value;
  const kind = kindOf(url, mime);
  if (!kind) return;
  if (kind === 'dash') state.dash = true;
  else {
    const limit = kind === 'playlists' ? KEEP_PLAYLISTS : KEEP_SEGMENTS;
    state[kind] = newest([{ url, time: timeStamp, frameId }, ...state[kind]], limit);
  }
  save(tabId, state);
}

function kindOf(url, mime = '') {
  const path = new URL(url).pathname;
  if (/\.m3u8$/i.test(path) || /mpegurl/i.test(mime)) return 'playlists';
  if (/\.mpd$/i.test(path) || /dash\+xml/i.test(mime)) return 'dash';
  if (/\.(ts|m4s|m4v|m4a|mp4|aac|cmfv|cmfa)$/i.test(path) || /^(video|audio)\//i.test(mime)) return 'segments';
  return null;
}

// Without repeats, newest first.
function newest(items, limit) {
  const unique = new Map();
  for (const item of items.toSorted((a, b) => b.time - a.time)) {
    if (!unique.has(item.url)) unique.set(item.url, item);
  }
  return [...unique.values()].slice(0, limit);
}

// Asks for access to the site on an ordinary click and waits for the answer. Call right after the click: Chrome
// shows the request only if there was no more than one callback before it. That is why past refusals
// and the frame with the player are looked up at the same time. If access is there, Chrome asks nothing.
export function askAccess(tab) {
  const host = hostOf(tab);
  if (!host || isYouTube(host)) return Promise.resolve();
  return new Promise((resolve) => {
    let refused, frame;
    const ask = () => {
      if (refused === undefined || frame === undefined) return;
      const origins = sitePatterns(host);
      if (origins.some((o) => refused.includes(o))) return resolve();
      if (frame && !isYouTube(frame) && !refused.includes(sitePattern(frame))) origins.push(sitePattern(frame));
      chrome.permissions.request({ permissions: [MARK_PERMISSION], origins }, (granted) => {
        const error = chrome.runtime.lastError;
        if (error) console.warn('Access request:', error.message);
        if (error) return resolve();
        resolve(granted ? forgetRefusal(origins) : refuse(tab.id, origins));
      });
    };
    chrome.storage.local.get({ refused: [], tv: null }, (saved) => {
      if (saved && !saved.tv) return resolve(); // there will be no show: a TV has to be chosen first
      refused = saved?.refused ?? [];
      ask();
    });
    findPlayerFrame(tab.id, (found) => {
      frame = found;
      ask();
    });
  });
}

// Remembers a refusal, so as not to ask again on an ordinary click. Chrome does not tell “Deny” from a question
// closed without an answer, so only a second refusal in a row counts.
async function refuse(tabId, origins) {
  const open = await chrome.tabs.get(tabId).catch(() => null);
  if (!open) return; // the question disappeared together with the tab
  const { refused, refusedOnce } = await chrome.storage.local.get({ refused: [], refusedOnce: [] });
  const denied = [];
  for (const origin of origins) {
    if (!(await chrome.permissions.contains({ origins: [origin] }))) denied.push(origin);
  }
  const again = denied.filter((o) => refusedOnce.includes(o));
  await chrome.storage.local.set({
    refused: [...new Set([...refused, ...again])],
    refusedOnce: [...refusedOnce.filter((o) => !again.includes(o)), ...denied.filter((o) => !again.includes(o))],
  });
}

async function forgetRefusal(origins) {
  const { refused, refusedOnce } = await chrome.storage.local.get({ refused: [], refusedOnce: [] });
  const rest = (list) => list.filter((o) => !origins.includes(o));
  await chrome.storage.local.set({ refused: rest(refused), refusedOnce: rest(refusedOnce) });
}

// Asks for access to the site from the menu. The request goes at once: after any wait Chrome does not show it.
async function addSite(menuItemId, tab) {
  let origins = [menuItemId];
  if (menuItemId === MENU_ID) {
    const host = hostOf(tab);
    if (!host) return t('siteIsInternal');
    if (isYouTube(host)) return t('siteIsYouTube');
    origins = sitePatterns(host);
  }
  if (!(await chrome.permissions.request({ permissions: [MARK_PERMISSION], origins }))) {
    return t('siteNotAdded', t('accessDenied'));
  }
  await forgetRefusal(origins);
  if (menuItemId !== MENU_ID) chrome.contextMenus.remove(menuItemId);
  const frame = await offerFrame(tab.id);
  if (frame) return t('siteAddedButFrame', frame);
  return t('siteAdded');
}

// The name of the tab's site, empty for a browser page.
export function hostOf(tab) {
  const { protocol, hostname } = new URL(tab.url || 'about:blank');
  return /^https?:$/.test(protocol) ? hostname : '';
}

function sitePatterns(host) {
  return /(^|\.)twitch\.tv$/.test(host) ? [...TWITCH] : [sitePattern(host)];
}

function sitePattern(host) {
  return /^[\d.]+$|^\[/.test(host) ? `*://${host}/*` : `*://*.${host.replace(/^www\./, '')}/*`;
}

// The player is in a frame from another site: adds a menu item for it and returns the name of the site.
// The menu item itself keeps the address, there is no time to look for it on a click.
async function offerFrame(tabId) {
  const host = await new Promise((resolve) => findPlayerFrame(tabId, resolve));
  if (!host || isYouTube(host)) return null;
  const title = t('menuSite', host);
  chrome.contextMenus.create({ id: sitePattern(host), title, contexts: ['action'] }, () => {
    void chrome.runtime.lastError; // this item is already there
  });
  return host;
}

// On the added sites makes the list of requests that the page remembers longer.
async function keepRequests() {
  const { origins = [] } = await chrome.permissions.getAll();
  await chrome.scripting.unregisterContentScripts();
  if (origins.length === 0) return;
  await chrome.scripting.registerContentScripts([
    { id: 'requests', matches: origins, js: ['requests.js'], runAt: 'document_start', allFrames: true },
  ]);
}

export function isYouTube(host) {
  return /(^|\.)(youtube\.com|youtu\.be|youtube-nocookie\.com)$/.test(host);
}

// Returns { site } with data for the helper or { reason }: why the stream cannot be shown.
// found: how much of what was found, for the log.
export async function findSite(tab) {
  const host = hostOf(tab);
  if (!host) return { reason: t('notSite') };
  if (isYouTube(host)) return { reason: t('youTubeNoStream') };
  if (!(await chrome.permissions.contains({ origins: [`*://${host}/*`] }))) {
    return { reason: t('noSiteAccess') };
  }
  await loaded;
  const video = await playingVideo(tab.id);
  if (!video) {
    const frame = await offerFrame(tab.id);
    if (frame) return { reason: t('videoInFrame', frame) };
    return { reason: t('noPlayingVideo') };
  }
  if (video.drm) return { reason: t('videoProtected') };

  const { width, height, place, duration, languages } = video;
  const site = { width, height, place, duration, languages, file: '', playlists: [], segments: [] };
  if (/^https?:/.test(video.src)) {
    if (kindOf(video.src) === 'playlists') site.playlists = [video.src];
    else site.file = video.src;
    return { site, found: 'video at a single address' };
  }
  // The page itself remembers some of its requests, including those made before access was granted.
  const fromPage = video.requests.map((r) => ({ ...r, kind: kindOf(r.url) }));
  // A live player reads the playlist again, so right after access is granted it is worth waiting for.
  const deadline = Date.now() + (duration === 0 ? LIVE_WAIT : 0);
  for (;;) {
    const state = seen.get(tab.id) ?? emptyState();
    const urls = (kind, limit) => {
      const own = state[kind].filter((i) => i.frameId === video.frameId);
      const page = fromPage.filter((r) => r.kind === kind && r.time >= state.since);
      return newest([...(own.length > 0 ? own : state[kind]), ...page], limit).map((i) => i.url);
    };
    site.playlists = urls('playlists', KEEP_PLAYLISTS);
    site.segments = urls('segments', KEEP_SEGMENTS);
    const found = `playlists ${site.playlists.length}, segments ${site.segments.length}`;
    if (site.playlists.length > 0) return { site, found };
    if (state.dash || fromPage.some((r) => r.kind === 'dash' && r.time >= state.since)) {
      return { reason: t('siteUsesDash'), found };
    }
    if (Date.now() >= deadline) return { reason: t('streamNotSeen'), found };
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
}
