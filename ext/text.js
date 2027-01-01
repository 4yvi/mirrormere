// Texts for the user are in _locales. Reasons come from other parts of the extension and from the helper
// as { code, args }: there is no chrome.i18n there. An error message from Chrome comes as a ready string.

export function t(key, ...args) {
  return chrome.i18n.getMessage(key, args.map(String));
}

export function explain(reason) {
  if (typeof reason === 'string') return reason;
  const { code, args = [] } = reason;
  return t(code, ...args) || [code, ...args].join(' ');
}
