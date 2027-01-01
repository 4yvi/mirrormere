#!/bin/bash
# Puts the extension and the ready helper for Apple Silicon into dist/Mirrormere-<version>.zip.
# With an argument checks that it is the version in the manifest.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="$(sed -n 's/.*"version": "\(.*\)".*/\1/p' "$ROOT/ext/manifest.json")"
if [ "${1:-$VERSION}" != "$VERSION" ]; then
  echo "The manifest has version $VERSION, not $1." >&2
  exit 1
fi

NAME="Mirrormere-$VERSION"
rm -rf "$ROOT/dist/$NAME" "$ROOT/dist/$NAME.zip"
mkdir -p "$ROOT/dist/$NAME/bin"
(cd "$ROOT/helper" && GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$ROOT/dist/$NAME/bin/mirrormere-helper" .)
cd "$ROOT"
cp -R ext LICENSES "dist/$NAME/"
cp install.sh uninstall.sh README.md LICENSE THIRD_PARTY_NOTICES.md CHANGELOG.md "dist/$NAME/"
(cd dist && zip -qrX "$NAME.zip" "$NAME" -x "*.DS_Store")
echo "dist/$NAME.zip"
