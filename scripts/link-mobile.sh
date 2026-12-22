#!/usr/bin/env bash
#
# link-mobile.sh — a minimal C program links against a mobile artefact, once
# for every slice or ABI a release promises, with the platform's own linker.
#
#   link-mobile.sh ios <networkfs.xcframework.zip>     needs macOS with Xcode
#   link-mobile.sh android <networkfs.aar>             needs ANDROID_NDK_HOME
#
# It reads nothing but the artefact: the header, the library and the module
# map a consumer gets. A toolchain that is not there is a failure, never a skip.
set -euo pipefail

die() { echo "link-mobile: $*" >&2; exit 1; }

[ $# -eq 2 ] || die "usage: link-mobile.sh ios|android <artefact>"
[ -s "$2" ] || die "there is no $2"
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT

cat > "$work/consumer.c" <<'C'
#include "libnetworkfs.h"
int main(void) {
    char *version = networkfs_version();
    int missing = version == 0;
    networkfs_free(version);
    return missing;
}
C

ios() {   # $1 = artefact
    local xc slice dir arch sdk target got
    command -v xcrun >/dev/null || die "xcrun is not here: the iOS check needs macOS with Xcode"
    python3 -m zipfile -e "$1" "$work/ios"
    xc="$work/ios/networkfs.xcframework"
    printf '@import NetworkFS;\nint main(void) { networkfs_free(networkfs_version()); return 0; }\n' > "$work/module.m"
    # <slice>|<directory>|<architecture>|<sdk>|<target>
    while IFS='|' read -r slice dir arch sdk target; do
        [ -d "$xc/$dir" ] || die "$slice: the framework has no $dir"
        # The three system libraries README.md tells a consumer to link.
        xcrun --sdk "$sdk" clang -target "$target" -I "$xc/$dir/Headers" "$work/consumer.c" \
            "$xc/$dir/libnetworkfs.a" -framework CoreFoundation -framework Security -lresolv \
            -o "$work/$slice" || die "$slice: a consumer does not link"
        got="$(xcrun lipo -archs "$work/$slice")"
        [ "$got" = "$arch" ] || die "$slice: the consumer is $got, not $arch"
        xcrun --sdk "$sdk" clang -target "$target" -fmodules -fmodules-cache-path="$work/modules" \
            -I "$xc/$dir/Headers" -fsyntax-only "$work/module.m" || die "$slice: the NetworkFS module does not import"
        echo "link-mobile: $slice links"
    done <<'SLICES'
ios-arm64|ios-arm64|arm64|iphoneos|arm64-apple-ios15.0
ios-arm64-simulator|ios-arm64_x86_64-simulator|arm64|iphonesimulator|arm64-apple-ios15.0-simulator
ios-x86_64-simulator|ios-arm64_x86_64-simulator|x86_64|iphonesimulator|x86_64-apple-ios15.0-simulator
SLICES
}

android() {   # $1 = artefact
    local bin readelf abi triple machine dir align dynamic
    [ -n "${ANDROID_NDK_HOME:-}" ] || die "ANDROID_NDK_HOME is not set: scripts/ci-android-ndk.sh <dir> fetches the NDK"
    for bin in "$ANDROID_NDK_HOME"/toolchains/llvm/prebuilt/*/bin; do :; done
    readelf="$bin/llvm-readelf"
    [ -x "$readelf" ] || die "ANDROID_NDK_HOME=$ANDROID_NDK_HOME holds no NDK toolchain"
    python3 -m zipfile -e "$1" "$work/android"
    while IFS='|' read -r abi triple machine; do
        dir="$work/android/prefab/modules/networkfs/libs/android.$abi"
        [ -f "$dir/libnetworkfs.so" ] || die "$abi: the archive has no libnetworkfs.so"
        "$bin/${triple}24-clang" -I "$dir/include" "$work/consumer.c" -L "$dir" -lnetworkfs \
            -Wl,--no-undefined -o "$work/$abi" || die "$abi: a consumer does not link"
        "$readelf" -h "$work/$abi" | grep "Machine:.*$machine" >/dev/null || die "$abi: the consumer is not $machine"
        # The name the consumer will ask the loader for: a build path here
        # links and then fails on the device.
        dynamic="$("$readelf" -d "$work/$abi")"
        grep -F '[libnetworkfs.so]' <<<"$dynamic" >/dev/null || die "$abi: the consumer does not ask for libnetworkfs.so"
        # 64-bit devices with 16 KB pages refuse a library aligned to less.
        if [ "$abi" != armeabi-v7a ]; then
            for align in $("$readelf" -lW "$dir/libnetworkfs.so" | awk '$1 == "LOAD" { print $NF }'); do
                [ $((align)) -ge 16384 ] || die "$abi: a segment is aligned to $align, less than a 16 KB page"
            done
        fi
        echo "link-mobile: $abi links"
    done <<'ABIS'
arm64-v8a|aarch64-linux-android|AArch64
armeabi-v7a|armv7a-linux-androideabi|ARM
x86_64|x86_64-linux-android|X86-64
ABIS
}

case "$1" in
    ios) ios "$2" ;;
    android) android "$2" ;;
    *) die "unknown platform '$1'" ;;
esac
