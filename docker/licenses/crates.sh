#!/bin/sh
# Collect the license files of the crates.io packages in Cargo.lock files.
#
# Usage: crates.sh <list> <outdir>
#
# Each list line is "<name> <sha256> <url>" of a Cargo.lock; blank lines and
# lines starting with # are skipped. Every [[package]] with a checksum is
# downloaded from static.crates.io and verified against it. Only its top-level
# LICENSE*, LICENCE*, COPYING*, NOTICE*, UNLICENSE* and COPYRIGHT* files go to
# <outdir>/rust/<crate>-<version>/. Any failed download or checksum stops the
# script; a crate without such a file is reported on stderr.
set -eu

[ $# -eq 2 ] || { echo "usage: $0 <list> <outdir>" >&2; exit 2; }
list=$1
out=$2/rust
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

verify() {
    echo "$1  $2" | sha256sum -c - > /dev/null 2>&1 || { echo "checksum mismatch: $3" >&2; exit 1; }
}

# Servers reset a connection now and then, so a download gets five tries
get() {
    for pause in 1 2 4 8 0; do
        wget -q -T 30 -O "$1" "$2" && return
        sleep "$pause"
    done
    echo "download failed: $2" >&2
    return 1
}

grep -v -e '^#' -e '^[[:space:]]*$' "$list" | while read -r _ sum url; do
    get "$work/lock" "$url"
    verify "$sum" "$work/lock" "$url"
    awk '{ gsub(/"/, "") }
        $1 == "[[package]]" { n = v = "" }
        $1 == "name" { n = $3 }
        $1 == "version" { v = $3 }
        $1 == "checksum" { print n, v, $3 }' "$work/lock" >> "$work/all"
done

sort -u "$work/all" | while read -r crate version sum; do
    url=https://static.crates.io/crates/$crate/$crate-$version.crate
    get "$work/crate" "$url"
    verify "$sum" "$work/crate" "$url"
    files=$(tar -tzf "$work/crate" | grep -iE '^[^/]+/(licen[cs]e|copying|notice|unlicense|copyright)[^/]*$' || true)
    if [ -z "$files" ]; then
        echo "no license file: $crate-$version" >&2
        continue
    fi
    rm -rf "$work/x"
    mkdir -p "$work/x" "$out/$crate-$version"
    # crate file names contain no spaces
    echo "$files" | xargs tar -xzf "$work/crate" -C "$work/x"
    for f in $files; do
        install -m 0644 "$work/x/$f" "$out/$crate-$version/"
    done
done
