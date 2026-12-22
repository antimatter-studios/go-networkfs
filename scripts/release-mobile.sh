#!/usr/bin/env bash
#
# release-mobile.sh — the mobile files of a release: libnetworkfs, which holds
# every driver, for iOS and for Android.
#
#   release-mobile.sh names                     the files
#   release-mobile.sh build ios|android <dir>   one of them into dir
#   release-mobile.sh check <dir>               dir holds both, whole, and only them
#
# ONE LIBRARY, NOT NINE. Each Go archive carries its own Go runtime, and an
# application that linked two would run two. The combined library picks its
# driver at mount time, so a mobile application needs no other.
#
# scripts/release-archives.sh publishes these with the desktop archives, and
# scripts/link-mobile.sh proves that a consumer links against each.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

# The oldest systems the libraries load on, and part of what a release promises.
IOS_MIN=15.0
ANDROID_API=24

die() { echo "release-mobile: $*" >&2; exit 1; }

names() { printf '%s\n' networkfs.xcframework.zip networkfs.aar; }

# library <buildmode> <output> <extldflags>: GOOS, GOARCH and CC are the target.
library() {
    CGO_ENABLED=1 GOWORK=off go build -buildmode="$1" -trimpath \
        -ldflags="-s -w${3:+ -extldflags '$3'}" -o "$2" ./cmd/networkfs
}

ios_slice() {   # $1 = goarch, $2 = clang architecture, $3 = sdk, $4 = version flag, $5 = directory
    local clang sdk
    clang="$(xcrun --sdk "$3" --find clang)"
    sdk="$(xcrun --sdk "$3" --show-sdk-path)"
    mkdir -p "$5"
    echo "  building ios/$1 for $3"
    GOOS=ios GOARCH="$1" CC="$clang -isysroot $sdk -arch $2 $4=$IOS_MIN" \
        library c-archive "$5/libnetworkfs.a" ""
}

ios() {   # $1 = work directory, $2 = output file
    local work="$1" side
    command -v xcrun >/dev/null && command -v xcodebuild >/dev/null ||
        die "xcrun and xcodebuild are not here: the iOS framework needs macOS with Xcode"
    xcodebuild -version
    ios_slice arm64 arm64 iphoneos -miphoneos-version-min "$work/device"
    ios_slice arm64 arm64 iphonesimulator -mios-simulator-version-min "$work/sim-arm64"
    ios_slice amd64 x86_64 iphonesimulator -mios-simulator-version-min "$work/sim-amd64"
    # An .xcframework takes one library per platform, so the two simulator
    # slices travel as one file of two architectures.
    cmp "$work/sim-arm64/libnetworkfs.h" "$work/sim-amd64/libnetworkfs.h" ||
        die "libnetworkfs.h differs between the simulator architectures, so one header cannot serve both"
    mkdir "$work/sim"
    lipo -create "$work/sim-arm64/libnetworkfs.a" "$work/sim-amd64/libnetworkfs.a" -output "$work/sim/libnetworkfs.a"
    cp "$work/sim-arm64/libnetworkfs.h" "$work/sim/"
    for side in device sim; do
        mkdir "$work/$side/Headers"
        cp "$work/$side/libnetworkfs.h" "$work/$side/Headers/"
        cat > "$work/$side/Headers/module.modulemap" <<'MAP'
module NetworkFS {
    header "libnetworkfs.h"
    link "resolv"
    link framework "CoreFoundation"
    link framework "Security"
    export *
}
MAP
    done
    xcodebuild -create-xcframework \
        -library "$work/device/libnetworkfs.a" -headers "$work/device/Headers" \
        -library "$work/sim/libnetworkfs.a" -headers "$work/sim/Headers" \
        -output "$work/networkfs.xcframework"
    (cd "$work" && python3 -m zipfile -c out.zip networkfs.xcframework)
    mv "$work/out.zip" "$2"
}

android() {   # $1 = work directory, $2 = output file
    local work="$1" ndk="${ANDROID_NDK_HOME:-}" bin revision abi goarch goarm triple module dir
    [ -n "$ndk" ] || die "ANDROID_NDK_HOME is not set: scripts/ci-android-ndk.sh <dir> fetches the NDK"
    [ -f "$ndk/source.properties" ] || die "ANDROID_NDK_HOME=$ndk holds no NDK"
    for bin in "$ndk"/toolchains/llvm/prebuilt/*/bin; do :; done
    revision="$(sed -n 's/^Pkg.Revision *= *//p' "$ndk/source.properties")"
    echo "  Android NDK $revision"
    module="$work/aar/prefab/modules/networkfs"
    mkdir -p "$module"
    while IFS='|' read -r abi goarch goarm triple; do
        [ -x "$bin/$triple$ANDROID_API-clang" ] || die "NDK $revision has no $triple$ANDROID_API-clang"
        dir="$module/libs/android.$abi"
        mkdir -p "$dir/include"
        echo "  building $abi"
        # Without a soname a consumer records the path it linked, which no
        # device has; 16384 is the page size of newer 64-bit devices.
        GOOS=android GOARCH="$goarch" GOARM="$goarm" CC="$bin/$triple$ANDROID_API-clang" \
            library c-shared "$dir/libnetworkfs.so" "-Wl,-soname,libnetworkfs.so -Wl,-z,max-page-size=16384"
        # A header for each ABI: cgo writes the pointer size into it.
        mv "$dir/libnetworkfs.h" "$dir/include/"
        printf '{"abi": "%s", "api": %s, "ndk": %s, "stl": "none", "static": false}\n' \
            "$abi" "$ANDROID_API" "${revision%%.*}" > "$dir/abi.json"
    done <<'ABIS'
arm64-v8a|arm64||aarch64-linux-android
armeabi-v7a|arm|7|armv7a-linux-androideabi
x86_64|amd64||x86_64-linux-android
ABIS
    echo '{"schema_version": 2, "name": "networkfs", "dependencies": []}' > "$work/aar/prefab/prefab.json"
    echo '{"export_libraries": []}' > "$module/module.json"
    cat > "$work/aar/AndroidManifest.xml" <<XML
<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.antimatterstudios.networkfs">
    <uses-sdk android:minSdkVersion="$ANDROID_API" />
</manifest>
XML
    (cd "$work/aar" && python3 -m zipfile -c ../out.zip AndroidManifest.xml prefab)
    mv "$work/out.zip" "$2"
}

build() {   # $1 = platform, $2 = directory
    local work file
    case "$1" in
        ios) file=networkfs.xcframework.zip ;;
        android) file=networkfs.aar ;;
        *) die "unknown platform '$1', not one of: ios android" ;;
    esac
    work="$(mktemp -d)"
    # shellcheck disable=SC2064  # work is local, so it is read now
    trap "rm -rf '${work:?}'" EXIT
    mkdir -p "$2"
    "$1" "$work" "$(cd "$2" && pwd)/$file"
    echo "release-mobile: $file is in $2"
}

case "${1:-} $#" in
    "names 1") names ;;
    "build 3") build "$2" "$3" ;;
    "check 2") python3 scripts/mobile-check.py "$2" ;;
    *) die "usage: names | build ios|android <dir> | check <dir>" ;;
esac
