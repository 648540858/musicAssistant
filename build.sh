#!/bin/bash
# Package MusicAssistant and produce fnOS .fpk files.
# Requires fnpack (https://static2.fnnas.com/fnpack/fnpack-1.2.3-linux-amd64)
# for the official packaging step. If fnpack is missing, uses a manual fallback
# that matches the observed fnpack 1.2.3 output layout.
#
# 预构建产物模式：打包不再编译任何代码（x86 与 arm 使用同一打包方式）。
# - 二进制来自 prebuilt/（由 scripts/build-prebuilt.sh 生成）：
#   - musicassistant-x86_64：旧 glibc 容器（debian bullseye，glibc 2.31）内
#     CGO 构建，内置 go-astiav 转码（静态链接 FFmpeg n9.0 + libopus；输出
#     MAOP/Opus 分帧流，前端 WebCodecs 直接解码，无外部 ffmpeg CLI 回退）。
#     产物 glibc 符号需求 ≤ 2.31，兼容 glibc 较旧的目标机（fnOS）。
#     禁止用构建主机（glibc 2.44）直接 CGO 构建：会携带主机 libm 的新版本
#     符号（atan2f/sqrtf@GLIBC_2.43、cosh/sinh@2.44），目标机启动报
#     "version `GLIBC_2.4x' not found"。
#   - musicassistant-aarch64：CGO_ENABLED=0 纯 Go 交叉构建（!cgo 桩），
#     内置解码不可用，需转码的格式无法播放。
# - 打包只需要：prebuilt/ 产物 + 本脚本。不需要 docker / FFDEP / npm / Go。
# - 代码或前端变更需要更新产物时：先 ./scripts/build-prebuilt.sh，再 ./build.sh。
set -euo pipefail
cd "$(dirname "$0")"
PKG=musicassistant
APPNAME=musicassistant

# Compose the package LICENSE at build time: disclaimer on top (DISCLAIMER.txt)
# + MIT license text below (root LICENSE). The fnOS app center shows this file
# in its built-in "安装 - 协议许可" dialog, so the disclaimer is always bundled
# with the package even when the root LICENSE changes.
{
  cat DISCLAIMER.txt
  cat LICENSE
} > "${PKG}/LICENSE"

build_fpk() {
  local platform="$1"      # x86 | arm
  local arch="$2"          # x86_64 | aarch64
  local pre="prebuilt/musicassistant-${arch}"
  local out="musicassistant-${platform}.fpk"

  if [ ! -f "${pre}" ]; then
    echo "[${platform}] 缺少预构建产物 ${pre}；请先运行 ./scripts/build-prebuilt.sh" >&2
    exit 1
  fi

  # 清理历史可能残留的 ffmpeg 可执行文件（已全面改用内置解码，不做 CLI 回退）
  rm -f "${PKG}/app/bin/musicassistant" "${PKG}/app/bin/ffmpeg" || true
  echo "[${platform}] 使用预构建产物 ${pre}"
  cp "${pre}" "${PKG}/app/bin/musicassistant"
  chmod 0755 "${PKG}/app/bin/musicassistant"
  sed -i "s|^platform=.*|platform=${platform}|" "${PKG}/manifest"

  if command -v fnpack >/dev/null 2>&1; then
    echo "[${platform}] running fnpack..."
    fnpack build --directory "${PKG}"
    if [ -f "${PKG}/${APPNAME}.fpk" ]; then
      mv "${PKG}/${APPNAME}.fpk" "${out}"
    fi
  else
    echo "[${platform}] fnpack missing; producing manual .fpk (same layout as fnpack 1.2.3)"
    manual_pack "${PKG}" "${out}"
  fi

  echo "Wrote ${out}"
}

manual_pack() {
  local pkg="$1" out="$2"
  local tmp
  tmp="$(mktemp -d)"
  mkdir -p "${tmp}/inner" "${tmp}/outer"

  # Build inner app.tgz: contents of app/ at archive root plus duplicate config/
  mkdir -p "${tmp}/inner"
  cp -a "${pkg}/app/." "${tmp}/inner/"
  cp -a "${pkg}/config" "${tmp}/inner/config"
  find "${tmp}/inner" -name '.DS_Store' -delete
  chmod +x "${tmp}/inner/bin/musicassistant" 2>/dev/null || true
  ( cd "${tmp}/inner" && tar --format=ustar -czf "${tmp}/outer/app.tgz" bin ui config )

  # Copy manifest and append checksum line (MD5 of app.tgz bytes)
  cp -a "${pkg}/manifest" "${tmp}/outer/manifest"
  sum="$(md5sum "${tmp}/outer/app.tgz" | awk '{print $1}')"
  printf 'checksum = %s\n' "${sum}" >> "${tmp}/outer/manifest"

  # Bring the other outer-tar members into outer/ (LICENSE is packaged when
  # present, matching official fnpack behavior)
  cp -a "${pkg}/cmd"       "${tmp}/outer/cmd"
  cp -a "${pkg}/config"    "${tmp}/outer/config"
  cp -a "${pkg}/wizard"    "${tmp}/outer/wizard"
  cp -a "${pkg}/ICON.PNG"  "${tmp}/outer/ICON.PNG"
  cp -a "${pkg}/ICON_256.PNG" "${tmp}/outer/ICON_256.PNG"
  local members="manifest app.tgz cmd config ICON.PNG ICON_256.PNG wizard"
  if [ -f "${pkg}/LICENSE" ]; then
    cp -a "${pkg}/LICENSE" "${tmp}/outer/LICENSE"
    members="${members} LICENSE"
  fi

  # Outer tar (matches fnpack ordering)
  ( cd "${tmp}/outer" && tar --format=ustar -czf "${tmp}/outer.tar" ${members} )
  mv "${tmp}/outer.tar" "${out}"

  rm -rf "${tmp}"
}

case "${1:-all}" in
  x86) build_fpk x86 x86_64 ;;
  arm) build_fpk arm aarch64 ;;
  *)   build_fpk x86 x86_64; build_fpk arm aarch64 ;;
esac
