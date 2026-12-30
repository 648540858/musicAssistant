# prebuilt/ — 预构建二进制产物（显式 `--prebuilt` 打包用）

正常情况下 `./build.sh` 会使用仓库内 `third_party/` 的静态 C 依赖在本机编译，
产物写入 `build/bin/<arch>/musicassistant`，不会读取或覆盖本目录。
`./build.sh` 缺少编译环境时会跳过对应架构并提示安装方法，**不会自动回退**到这里；
如需直接使用这里的产物，请显式运行 `./build.sh --prebuilt [all|x86|arm]`。

| 文件 | 架构 | 说明 |
|---|---|---|
| `musicassistant-x86_64` | x86_64 | 旧版（动态链接 glibc，最高需求 GLIBC_2.29），仅作显式预构建打包 |
| `musicassistant-aarch64` | aarch64 | 旧版（动态链接 glibc），仅作显式预构建打包 |

注意：这里的旧产物是**动态链接**的；使用本机 `./build.sh` 编译出的新产物才是
全静态链接，不再受目标机 glibc 版本限制。这些预构建产物需要目标机提供 glibc ≥ 2.29
（x86）或对应版本（arm）。

更多构建说明见仓库根目录 `README.md` 的“开发”一节。
