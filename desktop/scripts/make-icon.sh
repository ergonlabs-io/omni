#!/bin/sh
# Remakes packaging/icon.png and packaging/icon.icns from packaging/omni_logo.png.
# Needs macOS (swift, sips, iconutil). Run from the repo root.
set -eu
tmp=$(mktemp -d)
trap 'command rm -rf "$tmp"' EXIT
swift scripts/make-icon.swift packaging/omni_logo.png "$tmp/icon-1024.png"
mkdir "$tmp/omni.iconset"
for s in 16 32 128 256 512; do
  sips -z $s $s "$tmp/icon-1024.png" --out "$tmp/omni.iconset/icon_${s}x${s}.png" >/dev/null
  d=$((s * 2))
  sips -z $d $d "$tmp/icon-1024.png" --out "$tmp/omni.iconset/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns "$tmp/omni.iconset" -o packaging/icon.icns
command cp "$tmp/icon-1024.png" packaging/icon.png
