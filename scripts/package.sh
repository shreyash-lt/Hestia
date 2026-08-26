#!/usr/bin/env bash
# Package hestia for sharing with teammates: a zip of the source they can
# unzip and ./setup.sh. Source, not binaries — every member builds locally with
# their own Go, and that is also how they can read what they are running.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

OUT_DIR="${1:-$REPO_ROOT/dist}"
STAMP="$(date +%Y%m%d)"
NAME="hestia-$STAMP"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

echo "==> checking it builds and passes tests before shipping it"
go build ./... || { echo "build failed — not packaging"; exit 1; }
go test ./... -count=1 >/dev/null || { echo "tests failed — not packaging"; exit 1; }

echo "==> staging"
mkdir -p "$STAGE/$NAME"
# Everything needed to build and run; nothing generated.
for item in cmd internal prompts web scripts go.mod go.sum setup.sh README.md DESIGN.md; do
  [[ -e "$item" ]] && cp -R "$item" "$STAGE/$NAME/"
done
rm -rf "$STAGE/$NAME/build" "$STAGE/$NAME/dist"
find "$STAGE/$NAME" -name '.DS_Store' -delete

mkdir -p "$OUT_DIR"
ZIP="$OUT_DIR/$NAME.zip"
rm -f "$ZIP"
(cd "$STAGE" && zip -qr "$ZIP" "$NAME")

echo "==> $ZIP ($(du -h "$ZIP" | cut -f1))"
echo
echo "Send it with:"
echo "  unzip $NAME.zip && cd $NAME && ./setup.sh"
