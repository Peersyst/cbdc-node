#!/usr/bin/env bash
# Renders a tracked corridor config into the leg's state dir, resolving
# @CORRIDOR_SECRETS@ to the real path. Prints the rendered path on stdout.
#
#   source scripts/corridor/corridor-env.sh
#   cfg=$(./scripts/corridor/render-config.sh scripts/corridor/relayer-config.scenb.yml)
#   TZ=UTC ../ibc-relayer/bin/relayer --config "$cfg"
#
# WHY A RENDER STEP: neither consumer expands anything in a path. cosmos/ibc-relayer
# reads signing.keys_path with a bare os.ReadFile (cmd/relayer/main.go:226), and
# cosmos/ibc-attestor's `server` has no --keystore-path to override its config with.
# So a committed config could only name key material by a repo-relative path --
# which is the thing we are removing. The template carries a placeholder; the real
# path is filled in at run time, into a directory that is already gitignored.
set -euo pipefail

TEMPLATE="${1:?usage: render-config.sh <template>}"
[ -r "$TEMPLATE" ] || { echo "render-config: cannot read $TEMPLATE" >&2; exit 1; }
: "${CORRIDOR_SECRETS:?source scripts/corridor/corridor-env.sh first}"
: "${LEG_DIR:?source scripts/corridor/corridor-env.sh first}"

OUT="$LEG_DIR/$(basename "$TEMPLATE")"
mkdir -p "$LEG_DIR"
# 600 before content: the rendered file names the key material, and lands beside
# per-run state that is otherwise readable.
: >"$OUT"; chmod 600 "$OUT"
sed "s#@CORRIDOR_SECRETS@#$CORRIDOR_SECRETS#g" "$TEMPLATE" >>"$OUT"

if grep -q '@CORRIDOR_SECRETS@' "$OUT"; then
  echo "render-config: placeholder survived substitution in $OUT" >&2
  exit 1
fi

# Fail here rather than at the consumer's startup, where a missing key file is a
# stack trace rather than a sentence.
# Not `sed ... | while read`: that loop runs in a subshell, so its exit would be
# discarded and the render would report success with an unreadable key path.
while read -r path; do
  [ -z "$path" ] && continue
  [ -r "$path" ] || { echo "render-config: '$path' is not readable" >&2; exit 1; }
done < <(sed -nE "s/^[[:space:]]*(keys_path|keystore_path)[[:space:]]*[:=][[:space:]]*['\"]?([^'\"]*)['\"]?[[:space:]]*$/\2/p" "$OUT")

echo "$OUT"
