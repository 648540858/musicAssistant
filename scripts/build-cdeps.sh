#!/bin/bash
# 可选维护脚本：从源码重新构建 third_party/ 下的静态 C 依赖。
#
# 日常打包不需要运行本脚本——仓库已带好头文件与静态库，./build.sh 直接使用。
# 只有在升级 FFmpeg / libopus / Chromaprint 或需要修复第三方库时才使用：
#
#   ./scripts/build-cdeps.sh [all|amd64|arm64]
#
# 需要：curl（或 wget）、tar、make、gcc/g++、pkg-config、cmake、python3；
# 构建 arm64 还需要 aarch64-linux-gnu-gcc / aarch64-linux-gnu-g++。
# 下载与中间产物放在 .cache/cdeps/（已 gitignore），最终产物写回 third_party/。
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$PWD"
CACHE="${ROOT}/.cache/cdeps"
DL="${CACHE}/dl"
SRC="${CACHE}/src"
BUILD="${CACHE}/build"

FFMPEG_VERSION=n9.0
OPUS_VERSION=1.5.2
LAME_VERSION=3.100
CHROMAPRINT_VERSION=1.5.1
JOBS="${JOBS:-$(nproc 2>/dev/null || echo 4)}"
TARGET="${1:-all}"
case "${TARGET}" in
  all|amd64|arm64) ;;
  *) echo "用法: $0 [all|amd64|arm64]" >&2; exit 2 ;;
esac

for tool in curl tar make pkg-config cmake python3; do
  command -v "$tool" >/dev/null 2>&1 || { echo "缺少工具: $tool" >&2; exit 1; }
done

fetch() {
  local url="$1" out="$2"
  if [ ! -f "${out}" ]; then
    echo "[dl] ${url}"
    curl -fL --retry 3 -o "${out}.part" "${url}"
    mv "${out}.part" "${out}"
  fi
}

mkdir -p "${DL}" "${SRC}" "${BUILD}" \
  "${ROOT}/third_party/ffmpeg-${FFMPEG_VERSION}" \
  "${ROOT}/third_party/chromaprint-${CHROMAPRINT_VERSION}"
fetch "https://github.com/xiph/opus/releases/download/v${OPUS_VERSION}/opus-${OPUS_VERSION}.tar.gz" "${DL}/opus-${OPUS_VERSION}.tar.gz"
fetch "https://downloads.sourceforge.net/project/lame/lame/${LAME_VERSION}/lame-${LAME_VERSION}.tar.gz" "${DL}/lame-${LAME_VERSION}.tar.gz"
fetch "https://github.com/FFmpeg/FFmpeg/archive/refs/tags/${FFMPEG_VERSION}.tar.gz" "${DL}/ffmpeg-${FFMPEG_VERSION}.tar.gz"
fetch "https://github.com/acoustid/chromaprint/releases/download/v${CHROMAPRINT_VERSION}/chromaprint-${CHROMAPRINT_VERSION}.tar.gz" "${DL}/chromaprint-${CHROMAPRINT_VERSION}.tar.gz"

normalize_pc() {
  local dir="$1"
  python3 - "${dir}" <<'PY'
import glob, re, sys
for path in sorted(glob.glob(sys.argv[1] + '/*.pc')):
    s = open(path).read()
    s = re.sub(r'^prefix=.*$', 'prefix=${pcfiledir}/..', s, flags=re.M)
    s = re.sub(r'^exec_prefix=.*$', 'exec_prefix=${prefix}', s, flags=re.M)
    s = re.sub(r'^libdir=.*$', 'libdir=${prefix}/lib', s, flags=re.M)
    s = re.sub(r'^includedir=.*$', 'includedir=${prefix}/include', s, flags=re.M)
    def fix_libs(m):
        line = re.sub(r'\s+-L/[^\s]*', '', m.group(0))
        out, seen = [], set()
        for p in line.split():
            if p == '-lm':
                if p in seen:
                    continue
                seen.add(p)
            out.append(p)
        return ' '.join(out)
    s = re.sub(r'^Libs:.*$', fix_libs, s, flags=re.M)
    s = re.sub(r'^Cflags:.*$', lambda m: ' '.join(p for p in m.group(0).split() if not p.startswith('-I/')), s, flags=re.M)
    open(path, 'w').write(s)
PY
}

build_arch() {
  local arch="$1" host="" cross_args=() cc=gcc cxx=g++
  if [ "${arch}" = "arm64" ]; then
    host=aarch64-linux-gnu
    cc=aarch64-linux-gnu-gcc
    cxx=aarch64-linux-gnu-g++
    command -v "${cc}" >/dev/null 2>&1 || { echo "缺少 ${cc}" >&2; exit 1; }
    cross_args=(--host="${host}")
  fi
  local work="${BUILD}/${arch}"
  local prefix="${work}/install"
  rm -rf "${work}"
  mkdir -p "${work}"

  echo "==== [${arch}] libopus ${OPUS_VERSION} ===="
  local opus_src="${work}/opus"
  tar -xzf "${DL}/opus-${OPUS_VERSION}.tar.gz" -C "${work}"
  mv "${work}/opus-${OPUS_VERSION}" "${opus_src}"
  ( cd "${opus_src}" && \
    ./configure --prefix="${prefix}" --disable-shared --enable-static --disable-doc --disable-extra-programs "${cross_args[@]}" && \
    make -j"${JOBS}" && make install )

  echo "==== [${arch}] LAME ${LAME_VERSION} ===="
  local lame_src="${work}/lame"
  tar -xzf "${DL}/lame-${LAME_VERSION}.tar.gz" -C "${work}"
  mv "${work}/lame-${LAME_VERSION}" "${lame_src}"
  # 只构建 libmp3lame 静态库（不构建 lame 命令行前端）。
  # 老版本 autoconf 脚本在 gcc 14+ 下需要放宽隐式声明/指针转换告警。
  ( cd "${lame_src}" && \
    CFLAGS="-O2 -Wno-implicit-function-declaration -Wno-int-conversion" \
    ./configure --prefix="${prefix}" --disable-shared --enable-static \
      --disable-frontend --disable-doc --disable-nls "${cross_args[@]}" && \
    make -j"${JOBS}" && make install )
  # LAME 不提供 pkg-config 文件：手写 lame.pc（FFmpeg 的 libmp3lame 检测依赖 pkg-config 名 lame）。
  # 部分发行版上 LAME 的 configure 会把库装到 lib64；统一拷一份到 lib/ 供 FFmpeg 与
  # 最终 third_party 布局（lib/）使用。
  mkdir -p "${prefix}/lib/pkgconfig"
  local lame_a
  lame_a="$(find "${prefix}" -name libmp3lame.a | head -1)"
  [ -n "${lame_a}" ] && [ "${lame_a}" != "${prefix}/lib/libmp3lame.a" ] && cp -a "${lame_a}" "${prefix}/lib/libmp3lame.a"
  cat > "${prefix}/lib/pkgconfig/lame.pc" <<EOF
prefix=${prefix}
exec_prefix=\${prefix}
libdir=\${prefix}/lib
includedir=\${prefix}/include

Name: lame
Description: LAME MP3 encoding library
Version: ${LAME_VERSION}
Libs: -L\${libdir} -lmp3lame -lm
Cflags: -I\${includedir}
EOF

  echo "==== [${arch}] FFmpeg ${FFMPEG_VERSION} ===="
  local ff_src="${work}/ffmpeg"
  tar -xzf "${DL}/ffmpeg-${FFMPEG_VERSION}.tar.gz" -C "${work}"
  mv "${work}/FFmpeg-${FFMPEG_VERSION}" "${ff_src}"
  # 配置与仓库现有静态库保持一致（见 internal/transcode 与 go-astiav 所需）。
  local ff_args=(
    --prefix="${prefix}"
    --extra-cflags="-I${prefix}/include"
    --extra-ldflags="-L${prefix}/lib"
    --pkg-config-flags="--static"
    --disable-shared --enable-static --disable-doc --disable-programs --disable-debug
    --disable-everything --disable-autodetect
    --enable-protocol=file
    --enable-demuxer='flac,mp3,dsf,ape,asf,aiff,mov,ogg,wav,iff'
    --enable-muxer='ogg,flac'
    --enable-decoder='flac,mp3,dsd_lsbf,dsd_msbf,dsd_lsbf_planar,dsd_msbf_planar,dst,ape,wmav1,wmav2,pcm_s16be,pcm_s16le,aac,alac,vorbis,opus,mp3adu'
    --enable-parser='flac,mpegaudio,aac,vorbis,opus'
    --enable-encoder='libopus,flac,libmp3lame'
    --enable-filter='aformat,aresample,asetnsamples,atrim'
    --enable-libopus
    --enable-libmp3lame
  )
  if [ "${arch}" = "arm64" ]; then
    # 交叉编译时 FFmpeg 默认查找 ${host}-pkg-config；容器内只有原生 pkg-config，需显式指定。
    ff_args+=(--enable-cross-compile --arch=aarch64 --target-os=linux --cc="${cc}" --cxx="${cxx}" --cross-prefix="${host}-" --pkg-config=pkg-config)
  fi
  ( cd "${ff_src}" && \
    PKG_CONFIG_PATH="${prefix}/lib/pkgconfig:${prefix}/lib64/pkgconfig" \
    PKG_CONFIG_LIBDIR="${prefix}/lib/pkgconfig:${prefix}/lib64/pkgconfig" \
    ./configure "${ff_args[@]}" && \
    make -j"${JOBS}" && make install )

  echo "==== [${arch}] Chromaprint ${CHROMAPRINT_VERSION} ===="
  local cp_src="${work}/chromaprint"
  tar -xzf "${DL}/chromaprint-${CHROMAPRINT_VERSION}.tar.gz" -C "${work}"
  mv "${work}/chromaprint-${CHROMAPRINT_VERSION}" "${cp_src}"
  local cmake_args=(
    -DCMAKE_INSTALL_PREFIX="${prefix}"
    -DCMAKE_POLICY_VERSION_MINIMUM=3.5
    -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF
    -DBUILD_TOOLS=OFF -DBUILD_TESTS=OFF
  )
  if [ "${arch}" = "arm64" ]; then
    cmake_args+=(-DCMAKE_SYSTEM_NAME=Linux -DCMAKE_SYSTEM_PROCESSOR=aarch64
      -DCMAKE_C_COMPILER="${cc}" -DCMAKE_CXX_COMPILER="${cxx}")
  fi
  cmake -S "${cp_src}" -B "${work}/chromaprint-build" "${cmake_args[@]}"
  cmake --build "${work}/chromaprint-build" -j"${JOBS}"
  cmake --install "${work}/chromaprint-build"

  echo "==== [${arch}] copy into third_party ===="
  local ff_dest="${ROOT}/third_party/ffmpeg-${FFMPEG_VERSION}/linux-${arch}"
  local cp_dest="${ROOT}/third_party/chromaprint-${CHROMAPRINT_VERSION}/linux-${arch}/lib"
  rm -rf "${ff_dest}" "${cp_dest}"
  mkdir -p "${ff_dest}/lib" "${ff_dest}/pkgconfig" "${cp_dest}"
  cp -a "${prefix}/include" "${ff_dest}/include"
  cp -a "${prefix}/lib/"libav*.a "${prefix}/lib/"libsw*.a "${ff_dest}/lib/"
  local opus_a
  opus_a="$(find "${prefix}" -name libopus.a | head -1)"
  cp -a "${opus_a}" "${ff_dest}/lib/libopus.a"
  cp -a "${prefix}/lib/pkgconfig/"*.pc "${ff_dest}/pkgconfig/" 2>/dev/null || true
  local opus_pc
  opus_pc="$(find "${prefix}" -name opus.pc | head -1)"
  [ -n "${opus_pc}" ] && cp -a "${opus_pc}" "${ff_dest}/pkgconfig/opus.pc"
  normalize_pc "${ff_dest}/pkgconfig"
  cp -a "${prefix}/lib/libmp3lame.a" "${ff_dest}/lib/libmp3lame.a"
  local cp_a
  cp_a="$(find "${prefix}" -name libchromaprint.a | head -1)"
  cp -a "${cp_a}" "${cp_dest}/libchromaprint.a"
  echo "[${arch}] done"
}

case "${TARGET}" in
  amd64) build_arch amd64 ;;
  arm64) build_arch arm64 ;;
  *) build_arch amd64; build_arch arm64 ;;
esac
