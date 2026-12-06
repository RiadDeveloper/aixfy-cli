# CMake toolchain file for building native C/C++ inside the Aixfy Termux
# prefix on the phone (aarch64). Used by worker D's native_cpp.go Termux
# mode, which invokes cmake with:
#   -DCMAKE_TOOLCHAIN_FILE=<this file> -DTERMUX_PREFIX=$PREFIX
#
# This is Termux clang, NOT the Android NDK: there is no NDK path, no
# sysroot and no android.toolchain.cmake anywhere in here. The compiler is
# the clang that first-run.sh installed into the prefix.
#
# Variables this file expects:
#   TERMUX_PREFIX  - cache variable, or the PREFIX environment variable.
#                    Both are the same directory: the Termux prefix
#                    (TermuxSetup.prefixDir(), e.g. <filesDir>/usr).
#                    The compiler paths below are derived from it.
#   CMAKE_BUILD_TYPE is left to the caller (native_cpp.go passes it).
#
# Usage from the shell (prefix already set up):
#   PREFIX=<prefix> cmake -DCMAKE_TOOLCHAIN_FILE=aarch64-termux.cmake \
#       -B build -S .
# or: cmake -DTERMUX_PREFIX=<prefix> -DCMAKE_TOOLCHAIN_FILE=... -B build -S .

if(NOT DEFINED TERMUX_PREFIX)
    if(DEFINED ENV{TERMUX_PREFIX})
        set(TERMUX_PREFIX "$ENV{TERMUX_PREFIX}" CACHE PATH "Termux prefix directory")
    elseif(DEFINED ENV{PREFIX})
        set(TERMUX_PREFIX "$ENV{PREFIX}" CACHE PATH "Termux prefix directory")
    else()
        message(FATAL_ERROR
            "aarch64-termux.cmake: TERMUX_PREFIX is not set. "
            "Pass -DTERMUX_PREFIX=<prefix> or set the PREFIX or "
            "TERMUX_PREFIX environment variable to the Termux prefix "
            "(TermuxSetup.prefixDir()).")
    endif()
endif()

# Re-export the resolved prefix into this cmake process's environment.
# try_compile's inner configure is a CHILD cmake process: it re-includes
# this toolchain file but does NOT inherit -D cache variables (verified
# on cmake 3.22.1), so without this export the inner configure would hit
# the FATAL_ERROR above and every project() call would fail. The child
# inherits the environment, so it re-resolves the same prefix here.
set(ENV{TERMUX_PREFIX} "${TERMUX_PREFIX}")

# $PREFIX may be a symlink (app files dir); resolve once so the compiler
# paths below are stable.
get_filename_component(TERMUX_PREFIX "${TERMUX_PREFIX}" REALPATH)

set(CMAKE_SYSTEM_NAME Linux)
set(CMAKE_SYSTEM_PROCESSOR aarch64)

# Termux clang, installed by first-run.sh from the termux-main repo.
set(CMAKE_C_COMPILER   "${TERMUX_PREFIX}/bin/clang")
set(CMAKE_CXX_COMPILER "${TERMUX_PREFIX}/bin/clang++")

# Search only inside the prefix for headers/libs; never fall back to the
# host. Programs are never built for the prefix itself (cmake, ninja etc.
# are already installed), so PROGRAM mode stays NEVER.
set(CMAKE_FIND_ROOT_PATH "${TERMUX_PREFIX}")
set(CMAKE_FIND_ROOT_PATH_MODE_PROGRAM NEVER)
set(CMAKE_FIND_ROOT_PATH_MODE_LIBRARY ONLY)
set(CMAKE_FIND_ROOT_PATH_MODE_INCLUDE ONLY)
set(CMAKE_FIND_ROOT_PATH_MODE_PACKAGE ONLY)

# No CMAKE_SYSROOT: Termux binaries link against the prefix directly
# ($PREFIX/lib) and Bionic, there is no sysroot directory to point at.
# RPATH is intentionally left to the caller; Termux binaries are loaded
# with the prefix on the loader path by the app's process environment.

# Keep the compilers honest about the target (clang defaults to the host
# triple on aarch64 Android, which is already aarch64-linux-android).
set(CMAKE_C_COMPILER_TARGET   "aarch64-linux-android")
set(CMAKE_CXX_COMPILER_TARGET "aarch64-linux-android")
