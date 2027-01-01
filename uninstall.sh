#!/bin/bash
# Removes exactly what install.sh put in place.
set -euo pipefail

APP_DIR="$HOME/Library/Application Support/Mirrormere"
rm -f "$APP_DIR/mirrormere-helper" "$APP_DIR/mirrormere-helper.new" "$APP_DIR/ffmpeg" "$APP_DIR/ffmpeg.new"
rmdir "$APP_DIR" 2>/dev/null || true
rm -f "$HOME/Library/Application Support/Google/Chrome/NativeMessagingHosts/ru.yvi4.mirrormere.json"

echo "The helper is removed. Remove the extension yourself at chrome://extensions."
echo "The log is still there: $HOME/Library/Logs/Mirrormere"
