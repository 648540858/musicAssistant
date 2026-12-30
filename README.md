# 音乐助手 MusicAssistant

自托管的本地音乐库管理工具，内嵌 Web 界面，面向飞牛（fnOS）部署。

**语言**：[简体中文]（本文件） · [English](README.en.md)

---

## 这个项目做什么

MusicAssistant 用于管理本地音乐文件库：扫描音乐文件建立曲库，为歌曲补全元数据（标题、歌手、专辑、年份、歌词、封面），提供编辑、播放、整理与清理能力，并可与飞牛音乐的收藏和歌单联动。所有写操作均可撤销。

## 主要功能

- **曲库扫描**：扫描音乐目录建立歌曲、艺术家、专辑曲库；再次扫描时仅处理有变化的文件，中断后可续扫。
- **元数据补全**：从 QQ音乐、酷狗、网易云、酷我、LRCLIB、iTunes 搜索匹配歌曲，对比候选结果后按字段补全（默认只填缺失字段）。
- **歌词与封面**：写入歌词、嵌入专辑封面；支持上传替换封面与回滚。
- **单曲编辑**：编辑弹窗中修改各标签字段，支持播放预览。
- **播放**：内置播放视图，含同步滚动歌词、封面背景、播放控制与音量调节。
- **整理清理**：检测重复歌曲与重复专辑；按模板整理文件名与目录结构，冲突自动跳过。
- **飞牛音乐联动**：收藏 / 取消收藏、歌单管理（新建、删除、加歌、移歌）、列表搜索与分页播放、歌单与收藏的备份导入。
- **操作历史**：所有编辑、刮削、整理操作均记录历史，可一键撤销。

支持格式：MP3、FLAC、DSF/DFF/APE、WMA、M4A、OGG、WAV、AIF/AIFF。

## 界面截图

<!-- 截图占位：请在此处插入界面截图（建议存放于 docs/screenshots/ 目录） -->

<!-- 曲库界面：![曲库界面](docs/screenshots/library.png) -->

<!-- 编辑弹窗：![编辑弹窗](docs/screenshots/edit.png) -->

<!-- 播放视图：![播放视图](docs/screenshots/player.png) -->

<!-- 设置页面：![设置页面](docs/screenshots/settings.png) -->

## 运行

### 本地运行

```bash
go build -o musicassistant ./cmd/musicassistant
./musicassistant --root /path/to/music --data-dir ./var --port 127.0.0.1:8080
```

访问 `http://127.0.0.1:8080/`。

### 部署为 fnOS 原生应用

```bash
./musicassistant \
  --root /vol1/music \
  --socket /var/apps/musicassistant/target/app.sock \
  --base-url /app/musicassistant \
  --data-dir /var/apps/musicassistant/var/data
```

或使用 `build.sh` 打包的 fpk（见「开发」一节）。

### 常用参数

```text
--root PATH              音乐库根目录，可重复指定
--port HOST:PORT         监听 TCP 地址
--socket FILE            监听 Unix socket（fnOS 网关模式）
--base-url /app/name     路由基础路径（fnOS gatewayPrefix）
--data-dir DIR           数据库与缓存目录
--provider qq,kugou      数据源顺序
--overwrite missing      missing | all | replace
--fnmusic-url URL        飞牛音乐地址
--fnmusic-user USER      飞牛音乐账号
--fnmusic-pass PASS      飞牛音乐密码
```

完整参数列表以 `./musicassistant --help` 为准。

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

所需工具链：`go`、`gcc`、`g++`、`pkg-config` 及静态 C 库（Debian/Ubuntu：`libc6-dev`；openSUSE：`glibc-devel-static`；Fedora：`glibc-static`）；构建 arm 另需 aarch64 交叉 `gcc`/`g++` 及对应静态库（SUSE 下为 `cross-aarch64-gcc16` + `cross-aarch64-glibc-devel`，可自动识别 `aarch64-linux-gnu-gcc` / `aarch64-suse-linux-gcc`，也可用 `ARM_CC`/`ARM_CXX` 覆盖）。

缺少对应架构的编译环境时，`./build.sh` 会跳过该架构并直接打印 SUSE/openSUSE、Fedora、Debian、Ubuntu 的安装命令，不会自动回退到 `prebuilt/`；如需直接打包预构建产物，请显式运行 `./build.sh --prebuilt [all|x86|arm]`。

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
