#!/usr/bin/env bash
#
# ci-android-ndk.sh — the newest stable Android NDK, unpacked into <dir>.
#
#   ci-android-ndk.sh <dir>
#
# Google's own package list names the versions, so none is written here. The
# list files betas under "stable" too, and only their file names tell. The
# archive is checked against the list's SHA-1 (all it publishes). Under
# GitHub Actions the path goes to later steps as ANDROID_NDK_HOME.
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: ci-android-ndk.sh <dir>" >&2; exit 2; }
site=https://dl.google.com/android/repository
mkdir -p "$1"
dir="$(cd "$1" && pwd)"
get() { curl -fsSL --retry 5 --retry-all-errors --connect-timeout 20 -o "$2" "$1"; }

get "$site/repository2-3.xml" "$dir/list.xml"
read -r version file sum < <(python3 - "$dir/list.xml" <<'PY'
import re, sys
import xml.etree.ElementTree as ET
found = []
for package in ET.parse(sys.argv[1]).getroot().iter("remotePackage"):
    if not package.get("path", "").startswith("ndk;") or package.find("channelRef").get("ref") != "channel-0":
        continue
    version = package.get("path")[4:]
    for archive in package.iter("archive"):
        url = archive.findtext("complete/url")
        if re.fullmatch(r"android-ndk-r\d+[a-z]?-linux(-x86_64)?\.zip", url):
            found.append(([int(n) for n in version.split(".")], version, url, archive.findtext("complete/checksum")))
if not found:
    sys.exit("ci-android-ndk: the package list names no stable Linux NDK")
print(*max(found)[1:])
PY
) || true
[ -n "${sum:-}" ] || { echo "ci-android-ndk: no NDK to fetch" >&2; exit 1; }
echo "ci-android-ndk: NDK $version ($file)"
get "$site/$file" "$dir/$file"
echo "$sum  $dir/$file" | sha1sum -c - >/dev/null
unzip -q "$dir/$file" -d "$dir"
rm "$dir/$file" "$dir/list.xml"
for ndk in "$dir"/android-ndk-*; do :; done
[ -f "$ndk/source.properties" ] || { echo "ci-android-ndk: $file held no NDK" >&2; exit 1; }
echo "ci-android-ndk: ANDROID_NDK_HOME=$ndk"
[ -z "${GITHUB_ENV:-}" ] || echo "ANDROID_NDK_HOME=$ndk" >> "$GITHUB_ENV"
