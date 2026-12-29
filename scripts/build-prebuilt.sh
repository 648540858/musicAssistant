#!/bin/bash
# 重建 prebuilt/ 预构建二进制（仅在代码/前端变更时使用；./build.sh 打包不依赖本脚本）。
#
# - x86：在旧 glibc 容器内 CGO 构建。构建主机 glibc 较新（如 2.44）时，主机
#   CGO 构建会把主机 libm 的新版本符号（atan2f/sqrtf@GLIBC_2.43、cosh/sinh@2.44）
#   写进二进制，glibc 较旧的目标机（fnOS）启动报 "version `GLIBC_2.4x' not found"。
#   debian bullseye 容器（glibc 2.31）内构建保证产物 glibc 需求 ≤ 2.31。
#   内置转码静态链接 FFDEP（FFmpeg n9.0 + libopus 最小化构建）。
# - arm：CGO_ENABLED=0 纯 Go 交叉构建（!cgo 桩：内置解码不可用，需转码的格式
#   无法播放；交叉编译限制，容器内无 aarch64 CGO 工具链）。
#
# 镜像 musicassistant-x86-builder 缺失时自动用 scripts/Dockerfile.x86-oldglibc 构建。
set -euo pipefail
cd "$(dirname "$0")/.."

FFDEP="${FFDEP:-/home/lin/soft/ffmpeg-n9.0}"
X86_DOCKER_IMAGE="${X86_DOCKER_IMAGE:-musicassistant-x86-builder}"
ARM64_DOCKER_IMAGE="${ARM64_DOCKER_IMAGE:-musicassistant-arm64-builder}"
OUT=prebuilt

mkdir -p "${OUT}"

# ---- 前端构建：Vue 工程 → 静态产物 → Go 嵌入目录 ----
# 前端经 go:embed 嵌入二进制，重建产物前必须重新同步，否则嵌入旧前端。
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

# ---- x86：旧 glibc 容器内 CGO 构建 ----
if [ -d "${FFDEP}/include" ] && [ -d "${FFDEP}/lib" ]; then
  echo "[x86] 内置解码启用（CGO_ENABLED=1，静态链接 ${FFDEP}）"
  if ! command -v docker >/dev/null 2>&1; then
    echo "[x86] 错误：未找到 docker，无法进行旧 glibc 容器构建。" >&2
    echo "      构建主机 glibc 较新时直接 CGO 构建会携带 GLIBC_2.4x 符号，" >&2
    echo "      glibc 较旧的目标机启动报 version not found。" >&2
    exit 1
  fi
  if ! docker image inspect "${X86_DOCKER_IMAGE}" >/dev/null 2>&1 || \
     ! docker run --rm "${X86_DOCKER_IMAGE}" test -f /opt/chromaprint/lib/libchromaprint.a >/dev/null 2>&1; then
    echo "[x86] 镜像 ${X86_DOCKER_IMAGE} 不存在或缺少 Chromaprint，构建中（首次较慢）..."
    docker build -t "${X86_DOCKER_IMAGE}" -f scripts/Dockerfile.x86-oldglibc scripts
  fi
  echo "[x86] 容器内构建（旧 glibc 镜像 ${X86_DOCKER_IMAGE}，启用 Chromaprint）..."
  docker run --rm \
    -w /src \
    -v "${PWD}:/src" -v "${FFDEP}:/ffdep:ro" \
    -v "${HOME}/go/pkg/mod:/go/pkg/mod" \
    -v "${HOME}/.cache/go-build:/root/.cache/go-build" \
    -e GOPATH=/go \
    -e CGO_ENABLED=1 -e GOARCH=amd64 -e GOOS=linux \
    -e CGO_CFLAGS="-I/ffdep/include" \
    -e CGO_LDFLAGS="-L/ffdep/lib -L/ffdep/lib64 -L/opt/chromaprint/lib -Wl,--as-needed -ldl" \
    -e PKG_CONFIG_PATH="/ffdep/lib/pkgconfig:/ffdep/lib64/pkgconfig" \
    "${X86_DOCKER_IMAGE}" \
    go build -tags chromaprint -trimpath -ldflags="-s -w" -o "/src/${OUT}/musicassistant-x86_64" ./cmd/musicassistant

  # 校验：产物 glibc 符号需求必须 ≤ 2.31（容器基线），否则目标机可能无法启动
  if command -v objdump >/dev/null 2>&1; then
    maxver="$(objdump -T "${OUT}/musicassistant-x86_64" 2>/dev/null | grep -oE 'GLIBC_[0-9.]+' | sort -uV | tail -1 || true)"
    echo "[x86] 产物最高 glibc 符号需求：${maxver:-（无动态符号）}"
    case "${maxver}" in
      GLIBC_2.3[2-9]|GLIBC_2.[4-9][0-9]|GLIBC_[3-9].*)
        echo "[x86] 错误：产物携带超出容器基线（glibc 2.31）的符号，拒绝交付。" >&2
        exit 1 ;;
    esac
  fi
else
  echo "[x86] 未找到内置转码依赖 ${FFDEP}（需 include/ 与 lib/），跳过 x86 重建。" >&2
  echo "      prebuilt/musicassistant-x86_64 保持旧产物；打包仍可使用。" >&2
fi

# ---- arm：aarch64 CGO 交叉构建（内置解码 + Chromaprint）----
echo "[arm] 使用 aarch64 交叉工具链构建（CGO_ENABLED=1，启用 Chromaprint）..."
if ! command -v docker >/dev/null 2>&1; then
  echo "[arm] 错误：未找到 docker，无法进行 aarch64 交叉构建。" >&2
  exit 1
fi
if ! docker image inspect "${ARM64_DOCKER_IMAGE}" >/dev/null 2>&1 || \
   ! docker run --rm "${ARM64_DOCKER_IMAGE}" test -f /opt/chromaprint-arm64/lib/libchromaprint.a >/dev/null 2>&1; then
  echo "[arm] 镜像 ${ARM64_DOCKER_IMAGE} 不存在或缺少 arm64 依赖，构建中（首次很慢）..."
  docker build -t "${ARM64_DOCKER_IMAGE}" -f scripts/Dockerfile.arm64-builder scripts
fi
docker run --rm \
  -w /src \
  -v "${PWD}:/src" \
  -v "${HOME}/go/pkg/mod:/go/pkg/mod" \
  -v "${HOME}/.cache/go-build:/root/.cache/go-build" \
  -e GOPATH=/go \
  -e CGO_ENABLED=1 -e GOARCH=arm64 -e GOOS=linux \
  -e CC=aarch64-linux-gnu-gcc -e CXX=aarch64-linux-gnu-g++ \
  -e CGO_CFLAGS="-I/opt/ffdep-arm64/include" \
  -e CGO_LDFLAGS="-L/opt/ffdep-arm64/lib -L/opt/ffdep-arm64/lib64 -L/opt/chromaprint-arm64/lib -Wl,--as-needed -ldl" \
  -e PKG_CONFIG_PATH="/opt/ffdep-arm64/lib/pkgconfig" \
  "${ARM64_DOCKER_IMAGE}" \
  go build -tags chromaprint -trimpath -ldflags="-s -w" -o "/src/${OUT}/musicassistant-aarch64" ./cmd/musicassistant

# 校验 arm 产物架构
if command -v file >/dev/null 2>&1; then
  file "${OUT}/musicassistant-aarch64"
fi

echo "完成：${OUT}/musicassistant-x86_64、${OUT}/musicassistant-aarch64"
echo "接下来：./build.sh 打包（不编译）"
