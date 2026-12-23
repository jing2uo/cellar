#!/bin/sh
# Builds the tools cellar embeds (internal/tools) for one architecture:
#
#   7zz         7-Zip's own static Linux build (7zzs), as released
#   cabextract  built here from its release, statically, with the libmspack
#               copy its source carries
#
# Both are pinned by sha256. Each goes into internal/tools/bin/<arch>/ as
# <name>.gz, beside the licence texts. Downloads are kept in .cache/tools.
#
#   scripts/tools.sh [amd64|arm64]   (default: go env GOARCH)
#
# cabextract is compiled natively, with the host's cc: build on the
# architecture you build for.
set -eu

arch=${1:-$(go env GOARCH)}
case $arch in
amd64) sz_tar=7z2606-linux-x64.tar.xz sz_sum=2b539cf067b2ad48e1baa5093dbaa8818b73542d1222a0ffde9dc5f2922ea62e ;;
arm64) sz_tar=7z2606-linux-arm64.tar.xz sz_sum=edcc408aacce77da5223728f2eceb5e9f6dc713b8a9df934ad21e2a7f7560627 ;;
*) echo "tools.sh: no tools for $arch" >&2; exit 1 ;;
esac
sz_url=https://github.com/ip7z/7zip/releases/download/26.06/$sz_tar
cab_ver=1.12
cab_tar=cabextract-$cab_ver.tar.gz
cab_url=https://www.cabextract.org.uk/$cab_tar
# The same file, for when upstream's site cannot be reached (from GitHub's
# runners, at times).
cab_mirror=https://distfiles.macports.org/cabextract/$cab_tar
cab_sum=8f39ad5f9c076b9c62c67dea4f8649e75dcc16899a2d8122ca32ba68262cb713

root=$(cd "$(dirname "$0")/.." && pwd)
cache=$root/.cache/tools
out=$root/internal/tools/bin/$arch
mkdir -p "$cache" "$out"

# fetch FILE SHA256 URL...: into the cache once, from the first URL that
# answers, checked every time.
fetch() {
	file=$1 sum=$2
	shift 2
	if [ ! -f "$cache/$file" ]; then
		for url; do
			curl -fsSL --connect-timeout 15 --retry 2 -o "$cache/$file.part" "$url" || continue
			mv "$cache/$file.part" "$cache/$file"
			break
		done
		[ -f "$cache/$file" ] || { echo "tools.sh: cannot download $file" >&2; exit 1; }
	fi
	echo "$sum  $cache/$file" | sha256sum -c --quiet - || {
		rm -f "$cache/$file"
		echo "tools.sh: $file does not match its sha256" >&2
		exit 1
	}
}

fetch "$sz_tar" "$sz_sum" "$sz_url"
fetch "$cab_tar" "$cab_sum" "$cab_url" "$cab_mirror"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# 7-Zip: the static build, and its licence (LGPL, BSD and the unRAR terms).
tar -xJf "$cache/$sz_tar" -C "$work" 7zzs License.txt
gzip -9 -n -c "$work/7zzs" > "$out/7zz.gz"
cp "$work/License.txt" "$out/7zz-LICENSE.txt"

# cabextract (GPL-3.0-or-later; its libmspack is LGPL-2.1).
tar -xzf "$cache/$cab_tar" -C "$work"
(
	cd "$work/cabextract-$cab_ver"
	./configure --quiet --disable-dependency-tracking LDFLAGS=-static >/dev/null
	make --quiet >/dev/null
	strip cabextract
	./cabextract --version >/dev/null
)
gzip -9 -n -c "$work/cabextract-$cab_ver/cabextract" > "$out/cabextract.gz"
cp "$work/cabextract-$cab_ver/COPYING" "$out/cabextract-LICENSE.txt"

echo "tools for $arch: 7-Zip 26.06, cabextract $cab_ver -> ${out#$root/}"
