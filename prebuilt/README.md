# prebuilt/ — 预构建二进制产物

`./build.sh` 打包直接复制这里的二进制，**不再编译**（x86 与 arm 使用同一打包方式：
复制对应产物 → 打 manifest → 打包）。

| 文件 | 架构 | 构建方式 | 内置解码 | Chromaprint 指纹 |
|---|---|---|---|---|
| `musicassistant-x86_64` | x86_64 | 旧 glibc 容器（debian bullseye，glibc 2.31）内 CGO 构建，静态链接 FFmpeg n9.0 + libopus + Chromaprint | ✅ MAOP/Opus 转码 | ✅ |
| `musicassistant-aarch64` | aarch64 | aarch64 交叉构建容器（debian bullseye 工具链）内 CGO 构建，静态链接 FFmpeg n9.0 + libopus + Chromaprint | ✅ MAOP/Opus 转码 | ✅ |

## 为什么 x86 必须来自旧 glibc 容器

构建主机 glibc（2.44）比目标机（fnOS）新时，主机 CGO 构建会把主机 libm 的
新版本符号写进二进制（实测：`atan2f/sqrtf@GLIBC_2.43`、`cosh/sinh@GLIBC_2.44`），
目标机启动报 `version 'GLIBC_2.44' not found`。容器（glibc 2.31）内构建保证
产物 glibc 需求 ≤ 2.31，兼容任何 glibc ≥ 2.31 的 x86_64 目标机。

## 重建产物（代码/前端变更时）

```bash
./scripts/build-prebuilt.sh   # 同步前端 + 容器构建 x86 + 交叉构建 arm
./build.sh                    # 打包（不编译）
```

- x86 镜像 `musicassistant-x86-builder` 缺失/缺少 Chromaprint 时，脚本会自动用
  `scripts/Dockerfile.x86-oldglibc` 构建（内含 Chromaprint 静态库）。
- arm 镜像 `musicassistant-arm64-builder` 缺失/缺少 arm64 依赖时，脚本会自动用
  `scripts/Dockerfile.arm64-builder` 构建（交叉编译 libopus + FFmpeg n9.0 + Chromaprint）。

## 当前产物

2026-12-29 构建：x86 二进制最高 glibc 符号需求 GLIBC_2.29（objdump 校验），
包含 Chromaprint 重复歌曲音频指纹与 MAOP/Opus 内置解码；内嵌前端含 WebCodecs
播放引擎、播放页安全环境检测、低质量检测与回收站彻底删除界面。
