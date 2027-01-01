#!/bin/sh
# Renews what follows from the versions of jpegli, libjxl, libavif, libvips and
# FFmpeg in the Dockerfile: the commit or SHA-256 beside each version, and the
# version in docker/SOURCES.md, README.md and docs/spec.md. Renovate runs it
# after each update; by hand: sh docker/pins.sh
#
# docker/SOURCES.md names the version the pins belong to, so a part whose
# version did not change is not downloaded. It is written last: after a
# failure, the next run starts over.

set -eu
cd "$(dirname "$0")/.."

tmp=$(mktemp)
trap 'rm -f "$tmp" "$tmp.out"' EXIT

fail() {
    echo "pins.sh: $1" >&2
    exit 1
}

# wanted <name of the ARG without _VERSION>
wanted() {
    sed -n "s/^ARG $1_VERSION=//p" Dockerfile
}

# documented <name of the part in docker/SOURCES.md>
documented() {
    sed -n "s/^| $1 \([0-9][0-9.]*[0-9]\).*/\1/p" docker/SOURCES.md
}

# replace <file> <sed expression> <text the file holds afterwards>
replace() {
    sed "$2" "$1" > "$tmp.out"
    grep -qF "$3" "$tmp.out" || fail "$1 does not name \"$3\""
    cat "$tmp.out" > "$1"
}

# document <file> <name of the part> <old version> <new version>: every line
# with the name and the old version
document() {
    pattern=$(echo "$3" | sed 's/\./\\./g')
    replace "$1" "/$2 $pattern/s/\([^0-9.]\)$pattern\([^0-9.]\|\.[^0-9]\)/\1$4\2/g" "$2 $4"
}

# checksum <url>
checksum() {
    curl -fsSL --retry 3 -o "$tmp" "$1" || fail "no download: $1"
    sha256sum "$tmp" | cut -d ' ' -f 1
}

# jpegli has no versions, the commit is all there is
new=$(sed -n 's/^ARG JPEGLI_COMMIT=\([0-9a-f]\{40\}\)$/\1/p' Dockerfile)
[ -n "$new" ] || fail "no commit of jpegli in the Dockerfile"
short=$(echo "$new" | cut -c 1-8)
replace docker/SOURCES.md "/^| jpegli /{s/jpegli [0-9a-f]\{8\}:/jpegli $short:/;s/[0-9a-f]\{40\}/$new/;}" "jpegli/tree/$new"

new=$(wanted LIBJXL)
old=$(documented libjxl)
if [ "$new" != "$old" ]; then
    # an annotated tag names its commit in the line with ^{}
    commit=$(git ls-remote https://github.com/libjxl/libjxl "refs/tags/v$new" "refs/tags/v$new^{}" | tail -n 1 | cut -f 1)
    [ -n "$commit" ] || fail "no tag v$new of libjxl"
    replace Dockerfile "s/^ARG LIBJXL_COMMIT=.*/ARG LIBJXL_COMMIT=$commit/" "LIBJXL_COMMIT=$commit"
    document docs/spec.md libjxl "$old" "$new"
    document docker/SOURCES.md libjxl "$old" "$new"
fi

new=$(wanted LIBAVIF)
old=$(documented libavif)
if [ "$new" != "$old" ]; then
    commit=$(git ls-remote https://github.com/AOMediaCodec/libavif "refs/tags/v$new" "refs/tags/v$new^{}" | tail -n 1 | cut -f 1)
    [ -n "$commit" ] || fail "no tag v$new of libavif"
    replace Dockerfile "s/^ARG LIBAVIF_COMMIT=.*/ARG LIBAVIF_COMMIT=$commit/" "LIBAVIF_COMMIT=$commit"
    document docs/spec.md libavif "$old" "$new"
    document docker/SOURCES.md libavif "$old" "$new"
fi

new=$(wanted VIPS)
old=$(documented libvips)
if [ "$new" != "$old" ]; then
    sum=$(checksum "https://github.com/libvips/libvips/releases/download/v$new/vips-$new.tar.xz")
    replace Dockerfile "s/^ARG VIPS_SHA256=.*/ARG VIPS_SHA256=$sum/" "VIPS_SHA256=$sum"
    document README.md libvips "$old" "$new"
    document docker/SOURCES.md libvips "$old" "$new"
fi

new=$(wanted FFMPEG)
old=$(documented FFmpeg)
if [ "$new" != "$old" ]; then
    sum=$(checksum "https://ffmpeg.org/releases/ffmpeg-$new.tar.xz")
    replace Dockerfile "s/^ARG FFMPEG_SHA256=.*/ARG FFMPEG_SHA256=$sum/" "FFMPEG_SHA256=$sum"
    document README.md FFmpeg "$old" "$new"
    document docker/SOURCES.md FFmpeg "$old" "$new"
fi
