#!/usr/bin/env bash
# Собирает ui/monaco.zip — редактор Monaco (MIT, https://github.com/microsoft/monaco-editor) без лишних языков интерфейса.
# Запускать только при обновлении версии: готовый архив лежит в репозитории.
set -euo pipefail
VERSION=0.58.0
cd "$(dirname "$0")/.."
OUT="$PWD/ui/monaco.zip"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
curl -fsSL "https://registry.npmjs.org/monaco-editor/-/monaco-editor-$VERSION.tgz" -o "$TMP/m.tgz"
# сумма публикуется реестром npm: защита от подмены по дороге
WANT=$(curl -fsSL "https://registry.npmjs.org/monaco-editor/$VERSION" | python3 -c 'import json,sys; print(json.load(sys.stdin)["dist"]["integrity"].split("-",1)[1])')
GOT=$(openssl dgst -sha512 -binary "$TMP/m.tgz" | base64 -w0)
[ "$WANT" = "$GOT" ] || { echo "контрольная сумма не совпала" >&2; exit 1; }
tar -xzf "$TMP/m.tgz" -C "$TMP"
cd "$TMP/package/min"
find . -name '*.d.ts' -delete
find vs/nls/lang -name '*.js' ! -name 'ru.js' -delete
cp ../LICENSE ../ThirdPartyNotices.txt .
rm -f "$OUT"
find . -type f | LC_ALL=C sort | TZ=UTC zip -9 -X -q "$OUT" -@
echo "$VERSION: $(du -h "$OUT" | cut -f1)"
