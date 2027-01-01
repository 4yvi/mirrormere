// The settings page: choosing the TV. The helper searches, here is only the list.
import { HOST } from './config.js';
import { savedTV, saveTV, sameTV, updateTV } from './tv.js';
import { t, explain } from './text.js';

const HELPER_TIMEOUT = 10_000; // ms, a search takes up to 4 seconds; a helper before 0.4 does not answer it
const HOME_IP = /^(10\.\d+|192\.168|172\.(1[6-9]|2\d|3[01]))\.\d+\.\d+$/;

const $ = (id) => document.getElementById(id);
let found = null; // the TVs found, null: not searched yet
let searching = false;

// One request, one run of the helper. ip: check only this address.
// Returns the TVs found or throws an error with ready-made text.
function findTVs(ip = '') {
  return new Promise((resolve, reject) => {
    const port = chrome.runtime.connectNative(HOST);
    const timer = setTimeout(() => {
      port.disconnect();
      reject(new Error(t('optionsOldHelper')));
    }, HELPER_TIMEOUT);
    port.onMessage.addListener((m) => {
      if (m.type !== 'found') return;
      clearTimeout(timer);
      port.disconnect();
      if (m.reasons) reject(new Error(t('optionsFailed', m.reasons.map(explain).join(': '))));
      else resolve(m.tvs ?? []);
    });
    port.onDisconnect.addListener(() => {
      clearTimeout(timer);
      const reason = chrome.runtime.lastError?.message ?? '';
      const missing = /host not found|forbidden/i.test(reason);
      reject(new Error(missing ? t('optionsNoHelper') : t('optionsHelperFailed', reason)));
    });
    port.postMessage({ type: 'find', tv: { ip } });
  });
}

// The name and the model come from the network, so only textContent.
function element(tag, text, className = '') {
  const el = document.createElement(tag);
  el.textContent = text;
  el.className = className;
  return el;
}

async function render() {
  const chosen = await savedTV();
  const isChosen = (tv) => Boolean(chosen) && sameTV(tv, chosen);
  const seen = (found ?? []).map((tv) => (isChosen(tv) ? { ...tv, mac: tv.mac || chosen.mac } : tv));
  const absent = chosen && !seen.some(isChosen);
  const items = (absent ? [chosen, ...seen] : seen).map((tv) => {
    const selected = isChosen(tv);
    const item = document.createElement('li');
    const button = element('button', '', 'tv');
    button.setAttribute('aria-pressed', selected);
    button.append(element('b', tv.name || tv.ip), element('span', [tv.model, tv.ip].filter(Boolean).join(', ')));
    if (selected) button.append(element('span', t('optionsSelected'), 'mark'));
    if (selected && found && absent) button.append(element('span', t('optionsNotSeen')));
    if (selected && !tv.mac) button.append(element('span', t('optionsNoMAC')));
    button.addEventListener('click', () => choose(tv));
    item.append(button);
    if (selected) {
      const forget = element('button', t('optionsForget'));
      forget.addEventListener('click', () => choose(null));
      item.append(forget);
    }
    return item;
  });
  $('list').replaceChildren(...items);
}

async function choose(tv) {
  await saveTV(tv);
  await render();
}

function setBusy(busy) {
  searching = busy;
  for (const button of [$('search'), $('manual').querySelector('button'), $('anyway')]) button.disabled = busy;
}

async function search() {
  if (searching) return;
  setBusy(true);
  $('status').textContent = t('optionsSearching');
  try {
    found = await findTVs();
    for (const tv of found) await updateTV(tv); // the chosen one could have changed its address
    $('status').textContent = found.length > 0 ? '' : t('optionsNothing');
  } catch (e) {
    found = null;
    $('status').textContent = e.message;
  }
  setBusy(false);
  await render();
}

async function checkAddress(event) {
  event.preventDefault();
  if (searching) return;
  const ip = $('ip').value.trim();
  $('anyway').hidden = true;
  if (!HOME_IP.test(ip) || ip.split('.').some((n) => n > 255)) {
    $('answer').textContent = t('optionsBadIP');
    return;
  }
  setBusy(true);
  $('answer').textContent = t('optionsSearching');
  try {
    const [tv] = await findTVs(ip);
    if (tv) {
      found = [tv, ...(found ?? []).filter((other) => !sameTV(other, tv))];
      await choose(tv);
      $('ip').value = '';
    }
    $('answer').textContent = tv ? '' : t('optionsNoAnswer', ip);
    $('anyway').hidden = Boolean(tv);
    $('anyway').onclick = async () => {
      $('answer').textContent = '';
      $('anyway').hidden = true;
      await choose({ ip, mac: '', udn: '', location: '', name: '', model: '' });
    };
  } catch (e) {
    $('answer').textContent = e.message;
  }
  setBusy(false);
}

document.documentElement.lang = chrome.i18n.getUILanguage();
document.title = t('optionsTitle');
for (const el of document.querySelectorAll('[data-text]')) el.textContent = t(el.dataset.text);
$('search').addEventListener('click', search);
$('manual').addEventListener('submit', checkAddress);
chrome.storage.onChanged.addListener((changes) => {
  if (changes.tv) render();
});
render();
search();
