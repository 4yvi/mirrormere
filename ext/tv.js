// The chosen TV: { ip, mac, udn, location, name, model }, kept in chrome.storage.local.
// If the address was typed in and the TV was silent, only ip is known, the helper learns the rest during a show.

export async function savedTV() {
  const { tv } = await chrome.storage.local.get({ tv: null });
  return tv;
}

export function saveTV(tv) {
  return tv ? chrome.storage.local.set({ tv }) : chrome.storage.local.remove('tv');
}

// Whether it is the same TV. Its address can change, its udn cannot.
export function sameTV(a, b) {
  return a.udn && b.udn ? a.udn === b.udn : a.ip === b.ip;
}

// Saves what is new about the TV if it is still the chosen one.
export async function updateTV(known) {
  const tv = await savedTV();
  if (tv && sameTV(tv, known)) await saveTV({ ...known, mac: known.mac || tv.mac });
}
