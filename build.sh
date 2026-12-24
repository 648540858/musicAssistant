#!/bin/bash
# Cross-compile MusicAssistant and produce fnOS .fpk files.
# Requires fnpack (https://static2.fnnas.com/fnpack/fnpack-1.2.3-linux-amd64)
# for the official packaging step. If fnpack is missing, uses a manual fallback
# that matches the observed fnpack 1.2.3 output layout.
#
# ffmpeg is NOT bundled by default: the app probes for a system ffmpeg at
# runtime (see resolveFFmpeg in audio.go). Set BUNDLE_FFMPEG=1 to bundle it
# into the x86 package anyway (~70MB larger).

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

# ---- 前端构建：Vue 工程 → 静态产物 → Go 嵌入目录 ----
# Vue 构建产物经 go:embed 嵌入 Go 二进制（internal/app/webdist，见 webui.go）。
# 打包时必须重新生成，否则会用旧前端产物。仓库内已提交一份当前产物，
# 保证无 npm 的环境也能 go build（此时跳过重建并提示）。
sync_webdist() {
  if ! command -v npm >/dev/null 2>&1; then
    echo "[web] 未找到 npm：跳过前端构建（使用 internal/app/webdist 现有产物）"
    return 0
  fi
  echo "[web] 构建 Vue 前端..."
  ( cd web && { [ -d node_modules ] || npm ci; } && npm run build )
  rm -rf internal/app/webdist
  cp -r web/dist internal/app/webdist
  echo "[web] 已同步到 internal/app/webdist（go:embed 嵌入二进制）"
}
sync_webdist

build_fpk() {
  local platform="$1"      # x86 | arm
  local goarch="$2"        # amd64 | arm64
  local out="musicassistant-${platform}.fpk"

  rm -f "${PKG}/app/bin/musicassistant" "${PKG}/app/bin/ffmpeg" || true
  echo "[${platform}] compiling Go binary..."
  CGO_ENABLED=0 GOARCH="${goarch}" GOOS=linux go build -trimpath -ldflags="-s -w" -o "${PKG}/app/bin/musicassistant" ./cmd/musicassistant
  if [ "${BUNDLE_FFMPEG:-0}" = "1" ]; then
    if [ "${platform}" = "x86" ] && [ -x /home/lin/soft/ffmpeg/ffmpeg ]; then
      echo "[${platform}] bundling ffmpeg for audio streaming transcode..."
      cp /home/lin/soft/ffmpeg/ffmpeg "${PKG}/app/bin/ffmpeg"
      chmod +x "${PKG}/app/bin/ffmpeg"
    else
      echo "[${platform}] BUNDLE_FFMPEG=1 但 ffmpeg 源不存在，跳过捆绑（运行时仍会自动探测系统 ffmpeg）"
    fi
  else
    echo "[${platform}] 不捆绑 ffmpeg（运行时自动探测系统 ffmpeg；如需捆绑请用 BUNDLE_FFMPEG=1）"
  fi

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
  x86) build_fpk x86 amd64 ;;
  arm) build_fpk arm arm64 ;;
  *)   build_fpk x86 amd64; build_fpk arm arm64 ;;
esac
