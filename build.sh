#!/bin/bash
# Build and package MusicAssistant into fnOS .fpk files.
#
# 仓库自带全部 C 依赖（third_party/：FFmpeg n9.0 + libopus 1.5.2 +
# Chromaprint 1.5.1 的头文件与 x86_64/aarch64 静态库），默认在本机用
# Go + gcc(CGO) 编译并打包，不依赖 Docker、/home/lin/soft 或 fnpack：
# - 前端默认使用已入库的 internal/app/webdist（go:embed）；仅在 BUILD_WEB=1
#   时才调用 npm 重新构建前端。
# - 二进制默认输出到 build/bin/<arch>/musicassistant，不覆盖 prebuilt/。
# - 产物使用全静态链接（-linkmode external -extldflags "-static"），不依赖
#   目标机 glibc 版本，解决旧 fnOS 上 "version `GLIBC_2.4x' not found"。
# - fnpack 可选；缺失时使用与 fnpack 1.2.3 相同布局的手工打包。
#
# 用法：
#   ./build.sh [all|x86|arm]          # 编译并打包（默认 all）
#   ./build.sh --prebuilt [all|x86|arm] # 不编译，用 prebuilt/ 产物打包
#   BUILD_WEB=1 ./build.sh [all|x86|arm] # 先重新构建前端再编译打包
#
# 所需工具链：go、gcc、g++、pkg-config；构建 arm 另需
# aarch64 交叉 gcc / g++（可用 ARM_CC/ARM_CXX 覆盖）。
# 缺少对应编译环境时会跳过该架构并打印 SUSE/Fedora/Debian/Ubuntu 安装方法；
# 如需直接使用已入库二进制，请显式传入 --prebuilt。
set -euo pipefail
cd "$(dirname "$0")"
ROOT="$PWD"
PKG=musicassistant
APPNAME=musicassistant
BUILD_DIR="${ROOT}/build"
THIRD="${ROOT}/third_party"

MODE=build
if [ "${1:-}" = "--prebuilt" ]; then
  MODE=prebuilt
  shift
fi
TARGET="${1:-all}"
case "${TARGET}" in
  all|x86|arm) ;;
  *)
    echo "用法: $0 [--prebuilt] [all|x86|arm]" >&2
    exit 2
    ;;
esac

# ---- 前端（默认复用已入库的 webdist，无需 node/npm）----
build_web() {
  if [ "${BUILD_WEB:-0}" != "1" ]; then
    if [ ! -f "${ROOT}/internal/app/webdist/index.html" ]; then
      echo "缺少 internal/app/webdist；请运行 BUILD_WEB=1 $0 重新构建前端" >&2
      exit 1
    fi
    echo "[web] 使用已入库 internal/app/webdist（设置 BUILD_WEB=1 可重新构建）"
    return 0
  fi
  if ! command -v npm >/dev/null 2>&1; then
    echo "[web] 错误：BUILD_WEB=1 但未找到 npm" >&2
    exit 1
  fi
  echo "[web] 构建 Vue 前端..."
  ( cd web && { [ -d node_modules ] || npm ci; } && npm run build )
  rm -rf internal/app/webdist
  cp -r web/dist internal/app/webdist
  echo "[web] 已同步到 internal/app/webdist（go:embed 嵌入二进制）"
}

# ---- 静态链接校验 ----
verify_static() {
  local bin="$1"
  if command -v file >/dev/null 2>&1; then
    if ! file "${bin}" | grep -q "statically linked"; then
      echo "错误：${bin} 不是静态链接产物：" >&2
      file "${bin}" >&2
      return 1
    fi
  fi
  if command -v readelf >/dev/null 2>&1; then
    if readelf -d "${bin}" 2>/dev/null | grep -qE 'NEEDED|Shared library:'; then
      echo "错误：${bin} 仍包含动态库依赖：" >&2
      readelf -d "${bin}" >&2
      return 1
    fi
  fi
  if command -v objdump >/dev/null 2>&1; then
    local glibc
    glibc="$(objdump -T "${bin}" 2>/dev/null | grep -oE 'GLIBC_[0-9.]+' | sort -uV | tail -1 || true)"
    if [ -n "${glibc}" ]; then
      echo "错误：${bin} 仍包含动态 glibc 符号需求：${glibc}" >&2
      return 1
    fi
  fi
  echo "[static] 校验通过：${bin}" >&2
}

print_toolchain_help() {
  local platform="$1"
  echo ""
  if [ "${platform}" = "arm" ]; then
    cat <<'EOF'
[arm] 需要 Go、gcc/g++、pkg-config 以及 aarch64 交叉编译工具链（含静态 libc.a/libm.a）。
安装方法（任选对应系统）：
  SUSE/openSUSE:
    sudo zypper install -y go gcc g++ pkg-config glibc-devel-static cross-aarch64-gcc16 cross-aarch64-glibc-devel
  Fedora:
    sudo dnf install -y golang gcc gcc-c++ pkgconf-pkg-config glibc-static gcc-aarch64-linux-gnu gcc-c++-aarch64-linux-gnu
  Debian:
    sudo apt-get update && sudo apt-get install -y golang-go gcc g++ pkg-config libc6-dev gcc-aarch64-linux-gnu g++-aarch64-linux-gnu libc6-dev-arm64-cross
  Ubuntu:
    sudo apt-get update && sudo apt-get install -y golang-go gcc g++ pkg-config libc6-dev gcc-aarch64-linux-gnu g++-aarch64-linux-gnu libc6-dev-arm64-cross
提示：
  - 若系统自带 Go 版本低于 go.mod 要求，请安装官方 Go 工具链。
  - 交叉编译器不在 PATH 或名称不同，可设置 ARM_CC / ARM_CXX 后重试。
  - 验证静态库：aarch64-linux-gnu-gcc -print-file-name=libc.a（SUSE 为 aarch64-suse-linux-gcc）。
EOF
  else
    cat <<'EOF'
[x86] 需要 Go、gcc/g++、pkg-config 以及静态 C 库 libc.a/libm.a。
安装方法（任选对应系统）：
  SUSE/openSUSE:
    sudo zypper install -y go gcc g++ pkg-config glibc-devel-static
  Fedora:
    sudo dnf install -y golang gcc gcc-c++ pkgconf-pkg-config glibc-static
  Debian:
    sudo apt-get update && sudo apt-get install -y golang-go gcc g++ pkg-config libc6-dev
  Ubuntu:
    sudo apt-get update && sudo apt-get install -y golang-go gcc g++ pkg-config libc6-dev
提示：
  - 若系统自带 Go 版本低于 go.mod 要求，请安装官方 Go 工具链。
  - 验证静态库：gcc -print-file-name=libc.a 与 gcc -print-file-name=libm.a 应输出实际文件路径。
EOF
  fi
  echo "============================================================"
  echo ""
}

TOOLCHAIN_REASON=""
CC_BIN=""
CXX_BIN=""
toolchain_available() {
  local platform="$1" cc cxx cand cxx_cand
  TOOLCHAIN_REASON=""
  CC_BIN=""
  CXX_BIN=""

  if ! command -v go >/dev/null 2>&1; then
    TOOLCHAIN_REASON="未找到 go"
    return 1
  fi
  if ! command -v pkg-config >/dev/null 2>&1; then
    TOOLCHAIN_REASON="未找到 pkg-config"
    return 1
  fi

  if [ "${platform}" = "x86" ]; then
    cc="${X86_CC:-gcc}"
    cxx="${X86_CXX:-g++}"
    if ! command -v "${cc}" >/dev/null 2>&1; then
      TOOLCHAIN_REASON="未找到 gcc"
      return 1
    fi
    if ! command -v "${cxx}" >/dev/null 2>&1; then
      TOOLCHAIN_REASON="未找到 g++"
      return 1
    fi
  else
    cc=""
    cxx=""
    if [ -n "${ARM_CC:-}" ]; then
      cc="${ARM_CC}"
      if [ -n "${ARM_CXX:-}" ]; then
        cxx="${ARM_CXX}"
      elif [ "${cc%gcc}" != "${cc}" ]; then
        cxx="${cc%gcc}g++"
      fi
      if ! command -v "${cc}" >/dev/null 2>&1; then
        TOOLCHAIN_REASON="未找到 ARM_CC=${cc}"
        return 1
      fi
      if [ -z "${cxx}" ] || ! command -v "${cxx}" >/dev/null 2>&1; then
        TOOLCHAIN_REASON="未找到与 ARM_CC 配套的 ARM_CXX"
        return 1
      fi
    else
      for cand in aarch64-linux-gnu-gcc aarch64-suse-linux-gcc aarch64-redhat-linux-gcc; do
        if command -v "${cand}" >/dev/null 2>&1; then
          cxx_cand="${cand%gcc}g++"
          if command -v "${cxx_cand}" >/dev/null 2>&1; then
            cc="${cand}"
            cxx="${cxx_cand}"
            break
          fi
        fi
      done
      if [ -z "${cc}" ]; then
        TOOLCHAIN_REASON="未找到 aarch64 交叉工具链（aarch64-linux-gnu-gcc / aarch64-suse-linux-gcc）"
        return 1
      fi
    fi
  fi

  if [ ! -f "$("${cc}" -print-file-name=libc.a 2>/dev/null)" ] || \
     [ ! -f "$("${cc}" -print-file-name=libm.a 2>/dev/null)" ]; then
    TOOLCHAIN_REASON="缺少静态 C 库 libc.a/libm.a（${cc}）"
    return 1
  fi

  CC_BIN="${cc}"
  CXX_BIN="${cxx}"
}

# build_binary <platform> <goarch>，输出二进制路径
build_binary() {
  local platform="$1" goarch="$2"
  local deps="${THIRD}/ffmpeg-n9.0/linux-${goarch}"
  local cplib="${THIRD}/chromaprint-1.5.1/linux-${goarch}/lib"
  local out="${BUILD_DIR}/bin/${goarch}/musicassistant"
  local prearch
  case "${platform}" in
    x86) prearch=x86_64 ;;
    arm) prearch=aarch64 ;;
  esac
  local pre="${ROOT}/prebuilt/musicassistant-${prearch}"

  if [ "${MODE}" = "prebuilt" ]; then
    if [ ! -f "${pre}" ]; then
      echo "[${platform}] 错误：缺少预构建产物 ${pre}" >&2
      exit 1
    fi
    echo "[${platform}] 使用预构建产物 ${pre}" >&2
    if ! verify_static "${pre}" >/dev/null 2>&1; then
      echo "[${platform}] 警告：预构建产物 ${pre} 未通过静态链接校验（--prebuilt 模式继续）" >&2
    fi
    echo "${pre}"
    return 0
  fi

  if ! toolchain_available "${platform}"; then
    echo "[${platform}] 没有可用的编译环境：${TOOLCHAIN_REASON}；跳过 ${platform} 构建。" >&2
    print_toolchain_help "${platform}" >&2
    return 3
  fi

  local cc="${CC_BIN}" cxx="${CXX_BIN}"

  echo "[${platform}] 编译 bin/musicassistant（CGO，静态链接仓库内依赖）..." >&2
  mkdir -p "$(dirname "${out}")"
  if ! env \
    CGO_ENABLED=1 GOOS=linux GOARCH="${goarch}" \
    CC="${cc}" CXX="${cxx}" \
    CGO_CFLAGS="-I${deps}/include" \
    CGO_LDFLAGS="-L${deps}/lib -L${cplib} -ldl" \
    PKG_CONFIG_PATH="${deps}/pkgconfig" \
    PKG_CONFIG_LIBDIR="${deps}/pkgconfig" \
    go build -tags "chromaprint netgo osusergo" -trimpath \
      -ldflags '-s -w -linkmode external -extldflags "-static"' \
      -o "${out}" ./cmd/musicassistant >&2; then
    echo "[${platform}] 错误：编译失败" >&2
    return 1
  fi
  verify_static "${out}" || return 1
  echo "${out}"
}

# Compose the package LICENSE at build time: disclaimer on top (DISCLAIMER.txt)
# + MIT license text below (root LICENSE).
compose_license() {
  {
    cat DISCLAIMER.txt
    cat LICENSE
  } > "${PKG}/LICENSE"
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

  ( cd "${tmp}/outer" && tar --format=ustar -czf "${tmp}/outer.tar" ${members} )
  mv "${tmp}/outer.tar" "${out}"
  rm -rf "${tmp}"
}

build_fpk() {
  local platform="$1"   # x86 | arm
  local goarch="$2"     # amd64 | arm64
  local out="musicassistant-${platform}.fpk"
  local bin rc=0

  bin="$(build_binary "${platform}" "${goarch}")" || rc=$?
  if [ "${rc}" -eq 3 ]; then
    return 3
  elif [ "${rc}" -ne 0 ]; then
    return "${rc}"
  fi

  # 清理历史可能残留的 ffmpeg 可执行文件
  rm -f "${PKG}/app/bin/musicassistant" "${PKG}/app/bin/ffmpeg" || true
  cp "${bin}" "${PKG}/app/bin/musicassistant"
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

build_web
compose_license

BUILT=0
SKIPPED=0
FAILED=0
build_one() {
  local rc=0
  build_fpk "$1" "$2" || rc=$?
  case "${rc}" in
    0) BUILT=$((BUILT + 1)) ;;
    3) SKIPPED=$((SKIPPED + 1)) ;;
    *) FAILED=$((FAILED + 1)) ;;
  esac
}

case "${TARGET}" in
  x86) build_one x86 amd64 ;;
  arm) build_one arm arm64 ;;
  *)   build_one x86 amd64; build_one arm arm64 ;;
esac

echo "构建结果：成功 ${BUILT} 个，跳过 ${SKIPPED} 个，失败 ${FAILED} 个"
if [ "${FAILED}" -gt 0 ]; then
  exit 1
fi
if [ "${BUILT}" -eq 0 ]; then
  echo "没有生成任何 .fpk；请按上方提示安装编译环境后重试。" >&2
  exit 1
fi
