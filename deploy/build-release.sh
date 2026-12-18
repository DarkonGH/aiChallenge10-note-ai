#!/usr/bin/env bash
# Собирает релиз Note AI: Linux-бинарники API и observer + статика веба в один архив.
# Используется в GitHub Actions: build-release.yml (deploy.yml / provision.yml).
#
#   deploy/build-release.sh [output.tgz]
#
# По умолчанию архив кладётся в ./note-ai-release.tgz в корне репозитория.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DEFAULT_OUT="$ROOT/note-ai-release.tgz"
OUT="${1:-$DEFAULT_OUT}"
case "$OUT" in
/*) ;;
*) OUT="$PWD/$OUT" ;;
esac

cd "$ROOT"

if [ ! -d node_modules ]; then
	echo "release: installing npm dependencies"
	npm ci --no-audit --no-fund
fi

echo "release: building web"
npm run build:web

STAGE="$(mktemp -d "${TMPDIR:-/tmp}/note-ai-release.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT
chmod 755 "$STAGE"
mkdir -p "$STAGE/web"

echo "release: building API and observer (linux/amd64)"
(
	cd services/api
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags="-s -w" -o "$STAGE/note-ai" ./cmd/server
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags="-s -w" -o "$STAGE/noteai-observer" ./cmd/observer
)

cp -R apps/web/dist/. "$STAGE/web/"
find "$STAGE" -name '.DS_Store' -delete
find "$STAGE" -name '._*' -delete

mkdir -p "$(dirname "$OUT")"
COPYFILE_DISABLE=1 tar --no-xattrs -czf "$OUT" -C "$STAGE" .

echo "release: $OUT ($(du -h "$OUT" | cut -f1 | tr -d '[:space:]'))"
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum "$OUT"
else
	shasum -a 256 "$OUT"
fi
