#!/bin/bash
# Installs the helper and tells Chrome about it: the ready one from a release (bin/), otherwise builds it with Go.
# Does not touch files of others.
set -euo pipefail

HOST=ru.yvi4.mirrormere
EXTENSION_ID=pfjfikmpmhlkmhcipmbkemchbpcjnkpn
ROOT="$(cd "$(dirname "$0")" && pwd)"
APP_DIR="$HOME/Library/Application Support/Mirrormere"
HOSTS_DIR="$HOME/Library/Application Support/Google/Chrome/NativeMessagingHosts"
# The previous version was called tv-cast.
OLD_DIR="$HOME/Library/Application Support/tv-cast"

if ps -axo args= | awk -v path="$OLD_DIR/tvcast-helper" 'index($0, path) == 1 { found = 1 } END { exit !found }'; then
  echo "The helper of the previous version (tvcast-helper) is running: a show is on the TV." >&2
  echo "End the show with a click on the extension's icon and run ./install.sh again. Nothing was changed." >&2
  exit 1
fi

if [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" != 1 ]; then
  echo "Mirrormere needs a Mac with Apple Silicon. Nothing was changed." >&2
  exit 1
fi
if [ ! -f "$ROOT/bin/mirrormere-helper" ] && ! command -v go >/dev/null; then
  echo "There is no ready helper here, and building it needs Go: https://go.dev/dl/. Nothing was changed." >&2
  echo "The zip from the Releases page on GitHub has a ready one." >&2
  exit 1
fi

# ffmpeg 7 or newer; versions that cannot be read, such as nightly builds, do not count.
suits() {
  local version
  version="$("$1" -version 2>/dev/null)" || return 1
  [[ "$version" =~ ^ffmpeg\ version\ n?([0-9]+)\. ]] && [ "${BASH_REMATCH[1]}" -ge 7 ]
}

mkdir -p "$APP_DIR" "$HOSTS_DIR"
# First next to it, then swapped: this does not break a running helper.
rm -f "$APP_DIR/mirrormere-helper.new" "$APP_DIR/ffmpeg.new"
if [ -f "$ROOT/bin/mirrormere-helper" ]; then
  cp "$ROOT/bin/mirrormere-helper" "$APP_DIR/mirrormere-helper.new"
  # macOS marks downloaded files and may refuse to start them.
  xattr -d com.apple.quarantine "$APP_DIR/mirrormere-helper.new" 2>/dev/null || true
else
  (cd "$ROOT/helper" && GOOS=darwin GOARCH=arm64 go build -o "$APP_DIR/mirrormere-helper.new" .)
fi
chmod 755 "$APP_DIR/mirrormere-helper.new"
codesign --force --sign - --identifier "$HOST" "$APP_DIR/mirrormere-helper.new"
mv -f "$APP_DIR/mirrormere-helper.new" "$APP_DIR/mirrormere-helper"

FOUND="$(command -v ffmpeg || true)"
if [ -f "$ROOT/vendor/ffmpeg" ]; then
  cp -L "$ROOT/vendor/ffmpeg" "$APP_DIR/ffmpeg.new"
  chmod 755 "$APP_DIR/ffmpeg.new"
  mv -f "$APP_DIR/ffmpeg.new" "$APP_DIR/ffmpeg"
  echo "ffmpeg: from vendor/."
elif [ -n "$FOUND" ] && suits "$FOUND"; then
  # A link, not a copy: a copy would break when Homebrew updates the libraries of ffmpeg.
  ln -s "$FOUND" "$APP_DIR/ffmpeg.new"
  mv -f "$APP_DIR/ffmpeg.new" "$APP_DIR/ffmpeg"
  echo "ffmpeg: $FOUND."
elif [ -x "$APP_DIR/ffmpeg" ]; then
  echo "ffmpeg: the one installed before."
else
  echo "No ffmpeg 7 or newer: the Stream way will not work, Video and Tab will."
  echo "To add it: brew install ffmpeg, then run ./install.sh again."
fi

cat > "$HOSTS_DIR/$HOST.json" <<JSON
{
  "name": "$HOST",
  "description": "Mirrormere helper",
  "path": "$APP_DIR/mirrormere-helper",
  "type": "stdio",
  "allowed_origins": ["chrome-extension://$EXTENSION_ID/"]
}
JSON

rm -f "$OLD_DIR/tvcast-helper" "$OLD_DIR/ffmpeg" "$HOSTS_DIR/ru.yvi4.tvcast.json"
rmdir "$OLD_DIR" 2>/dev/null || true

echo "The helper is installed. Now in Chrome: chrome://extensions, turn on Developer mode,"
echo "“Load unpacked”, folder $ROOT/ext"
echo "If the extension was already loaded from this folder, click its reload button on chrome://extensions."
