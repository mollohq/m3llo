#!/bin/sh
# Removes a CMake build directory whose macOS SDK is gone.
#
# An Xcode update removes the versioned SDK folder that a CMake cache points
# at (MacOSX27.2.sdk went with Xcode 27.3). CMake then ignores
# CMAKE_OSX_SYSROOT, and every C file fails with "'stdlib.h' file not found".
# A build directory that is kept between runs stays broken until it is
# deleted, so check-full.sh and the macOS CI job call this before they
# configure. mello-sys/build.rs has the same rule for the build directory that
# cargo keeps in the target dir.
#
# Usage: scripts/ci/drop-stale-sdk-cache.sh <cmake build dir>
set -eu

dir="${1:?usage: drop-stale-sdk-cache.sh <cmake build dir>}"
[ -f "$dir/CMakeCache.txt" ] || exit 0

sysroot="$(sed -n 's/^CMAKE_OSX_SYSROOT:[A-Z]*=//p' "$dir/CMakeCache.txt")"
case "$sysroot" in
    /*) ;;
    # Empty, or an SDK name (iphoneos): nothing to check.
    *) exit 0 ;;
esac
if [ ! -d "$sysroot" ]; then
    echo "▸ $dir was configured against $sysroot, which is gone: starting the cache again"
    rm -rf "$dir"
fi
