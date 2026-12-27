#!/bin/sh
# Download the license texts of a manifest and verify each against its SHA-256.
#
# Usage: fetch.sh <manifest> <outdir>
#
# Each manifest line is "<directory> <sha256> <url>"; blank lines and lines
# starting with # are skipped. A file goes to <outdir>/<directory>/ under the
# last path segment of its URL, without the query. If that name is taken, it
# gets the whole URL path with dashes for slashes instead. A URL ending in
# ?format=TEXT (Gitiles) serves base64 and is decoded first; the SHA-256 is
# that of the decoded file. Any failed download or checksum stops the script.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <manifest> <outdir>" >&2; exit 2; }
manifest=$1
outdir=$2
tmp=$(mktemp)
trap 'rm -f "$tmp" "$tmp.base64"' EXIT

# Servers reset a connection now and then, so a download gets five tries
get() {
    for pause in 1 2 4 8 0; do
        wget -q -T 30 -O "$1" "$2" && return
        sleep "$pause"
    done
    echo "download failed: $2" >&2
    return 1
}

grep -v -e '^#' -e '^[[:space:]]*$' "$manifest" | while read -r dir sum url; do
    case $url in
        *'?format=TEXT') get "$tmp.base64" "$url" && base64 -d < "$tmp.base64" > "$tmp" ;;
        *) get "$tmp" "$url" ;;
    esac
    echo "$sum  $tmp" | sha256sum -c - > /dev/null 2>&1 || { echo "checksum mismatch: $url" >&2; exit 1; }

    path=${url#*://*/}
    path=${path%%\?*}
    name=${path##*/}
    mkdir -p "$outdir/$dir"
    if [ -e "$outdir/$dir/$name" ]; then
        name=$(echo "$path" | tr / -)
        [ ! -e "$outdir/$dir/$name" ] || { echo "name clash: $url" >&2; exit 1; }
    fi
    install -m 0644 "$tmp" "$outdir/$dir/$name"
done
