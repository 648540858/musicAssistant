# 音乐助手 MusicAssistant

自托管的本地音乐库管理工具，内嵌 Web 界面，面向飞牛（fnOS）部署。

**语言**：[简体中文]（本文件） · [English](README.en.md)

---

## 主要功能

- **曲库扫描**：扫描音乐目录建立数据索引；加速搜索。
- **音频指纹**：采集 Chromaprint 音频指纹。用于重复歌曲检测和AcoustID 在线识别。
- **元数据补全**：从多个数据源搜索匹配歌曲，对比候选结果后按字段补全，支持单曲补全和全量自动扫描不全。支持使用元数据字段刮削和音频指纹刮削两种方式。
- **播放**：内置播放视图，含同步滚动歌词，使用服务端实时转码为 Opus 并缓存，前端 WebCodecs 解码，实现秒播与快速定位；非安全环境（普通 HTTP 局域网地址）或浏览器不支持 WebCodecs 时自动回退为原生 `<audio>` 播放（浏览器可直放的格式直出原始文件，其余转码为 MP3 流）。
- **整理清理**：支持按照音频指纹进行进准的重复检测；重复文件可直接移入回收站；支持撤销。
- **低质量歌曲检测**：支持对与低质量歌曲进行批量检索后移除。
- **数据修复**：支持对于格式错误的音频文件进行修复；
- **飞牛音乐联动**：收藏 / 取消收藏、歌单管理（新建、删除、加歌、移歌）、列表搜索与滚动自动预加载、歌单与收藏的备份导入。
- **操作历史**：所有编辑、刮削、整理操作均记录历史，可一键撤销。

支持格式：MP3、FLAC、DSF/DFF/APE、WMA、M4A、OGG、WAV、AIF/AIFF。

## 界面截图

<!-- 截图占位：请在此处插入界面截图（建议存放于 docs/screenshots/ 目录） -->

曲库界面：![曲库界面](docs/screenshots/library.png) 

编辑弹窗：![编辑弹窗](docs/screenshots/edit.png) 

播放视图：![播放视图](docs/screenshots/player.png) 

设置页面：![设置页面](docs/screenshots/settings.png) 

## 运行

直接使用仓库的 `build.sh` 构建即可：

```bash
./build.sh
```

产出 `musicassistant-x86.fpk` 与 `musicassistant-arm.fpk`，可直接安装为 fnOS 原生应用。

## 开发

### 构建 fpk

仓库自带全部 C 依赖（`third_party/`：FFmpeg n9.0、libopus 1.5.2、Chromaprint 1.5.1 的头文件与 x86_64/aarch64 静态库），默认在本机用 Go + gcc(CGO) 直接编译并打包，不依赖 Docker、外部目录或 `fnpack`（缺失时自动改用手工打包）：

```bash
./build.sh            # 编译并打包 x86 + arm
./build.sh x86
./build.sh arm
./build.sh --prebuilt # 不编译，直接用 prebuilt/ 产物打包
BUILD_WEB=1 ./build.sh # 先 npm 构建前端再打包（默认复用已入库的 webdist）
```

产出 `musicassistant-x86.fpk` 与 `musicassistant-arm.fpk`，编译产物位于 `build/bin/<arch>/musicassistant`（已 gitignore，不覆盖 `prebuilt/`）。二进制全静态链接（`-linkmode external -extldflags "-static"`），不依赖目标机 glibc 版本。

所需环境依赖：`go`、`gcc`/`g++`（CGO）、`pkg-config` 及静态 C 库；构建 arm 另需 aarch64 交叉 `gcc`/`g++`。缺少某架构的编译环境时，`./build.sh` 会跳过该架构并打印安装命令。

升级 C 依赖时可选择性运行 `./scripts/build-cdeps.sh [all|amd64|arm64]` 从固定版本源码重建 `third_party/`（日常打包无需运行）。

---

## 协议与免责声明

本项目以 **MIT 协议**开源，详见 [LICENSE](LICENSE)。

### 免责声明

**本工具使用的第三方服务**：

- **QQ音乐、酷狗音乐、网易云音乐、酷我音乐**：通过其网页端接口获取歌曲搜索元数据、歌词与专辑封面（非官方公开 API）；
- **LRCLIB**：开源歌词库公开 API；
- **iTunes Search API**：Apple 公开搜索 API。

**可能的法律风险**（由使用者自行承担）：

1. **著作权**：歌词与专辑封面受著作权保护。本工具仅将抓取内容写入您本地的音乐文件供个人私人使用；不得用于商业用途、再分发或公开传播。
2. **服务条款**：调用上述音乐平台的网页接口可能违反相应平台的服务条款；接口可能随时失效或受限。
3. **数据合规**：请勿大规模批量采集；大规模抓取他人平台数据可能涉及《反不正当竞争法》《数据安全法》等法规的风险。
4. **担保免责**：软件按"原样"（AS IS）提供，不包含任何担保；作者不对因使用本软件引起的任何损失、数据问题或法律纠纷承担责任。
