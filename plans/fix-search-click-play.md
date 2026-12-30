# 修复：搜索出歌曲列表后，点击卡片播放按钮 → 列表再次刷新而不播放

## Context（问题背景）

**现象**：在曲库搜索框输入关键词、回车得到搜索结果后，点击歌曲卡片上的播放按钮，列表又刷新一次，歌曲并没有开始播放。

**根因（两个因素叠加）**：

1. **失焦触发了第二次重载** — `web/src/components/AppHeader.vue:114`：

   ```html
   <input id="q" v-model="q" ... @change="onSearchChange" @keydown.enter.prevent="onSearchChange" ... />
   ```

   原生 `change` 事件在输入框**失去焦点**且值与聚焦时不同时触发。用户流程：输入关键词 → 按 Enter（reload 第 1 次，搜索结果已显示，输入框仍保持焦点）→ 点击播放按钮 → 焦点离开输入框 → `change` 再次触发 → `onSearchChange` → reload 第 2 次（"再次刷新"）。

2. **重载时列表被同步清空，吞掉了正在进行的点击** — `web/src/stores/songs.js` 的 `fetchPage(false)` 在发请求前**同步**执行 `songs.value = []`：
   - `mousedown` 按下播放按钮 → blur/change → `reload()` → `songs.value = []`（同步）；
   - 微任务里 Vue 重渲染，把全部 `SongCard`（含被按住的播放按钮）从 DOM 移除；
   - 浏览器随后派发的 `mouseup`/`click` 是新的宏任务，此时按钮已不存在 → `@click.stop="emit('play', ...)"` 永远不会执行 → 不播放（"而不是播放"）。

两个因素单独看都"正常"，叠加后正好产生用户看到的现象。

## Approach（修复方案）

1. **核心修复（去重搜索重载）**：`AppHeader.vue` 记录"上次已应用搜索的 query"。Enter（显式操作）总是重载；失焦 `change` 仅在 query 相对上次已应用值有变化时才重载。这样"Enter 搜索完 → 点击播放"不再触发第 2 次重载，点击能正常落到播放按钮上。
2. **加固修复（重载不再清空旧列表）**：`songs.js` 的 `fetchPage(false)`（整表重载）改为**非破坏式**：请求期间保留旧列表，响应到达后原子替换为新第一页（仍走现有 seq 防陈旧校验）。这样任何在途的卡片点击（播放/编辑）都不会被重载吞掉。`SongCardList.vue` 模板本就有 `store.songs.length > 0` 时的加载态分支（"加载更多歌曲..."），与此改动兼容。

## Files to modify（要改的文件）

- `web/src/components/AppHeader.vue` — 搜索重载去重逻辑 + 模板事件绑定
- `web/src/stores/songs.js` — `fetchPage` 整表重载改为原子替换

## Reuse（复用现有代码）

- `songs.js` 现有 `listSeq` 防陈旧机制、`reload()` 的选中定位逻辑（依赖 `hasSong`/`loadedCount`/`totalCount`，替换语义保持不变）
- `SongCardList.vue` 已有的非空列表加载态显示分支
- `build.sh` 现有 `BUILD_WEB=1` 前端构建链路（web/dist → internal/app/webdist → go:embed → fpk）

## Steps（实施步骤）

- [x] **1. AppHeader.vue 搜索去重**
  - 新增模块级 `let appliedQuery = null`（上次已应用搜索的 query）。
  - 拆分为两个处理函数：
    - `onSearchEnter()`：总是 `store.reload()` 并记录 `appliedQuery = 当前 query`；
    - `onSearchBlurChange()`：query 与 `appliedQuery` 相同则跳过，否则重载并记录。
  - `clearSearch()` 清空后重载，同时重置 `appliedQuery`。
  - 模板改为 `@change="onSearchBlurChange" @keydown.enter.prevent="onSearchEnter"`（Esc 清空保持不变）。
- [x] **2. songs.js 非破坏式整表重载**
  - `fetchPage(false)`：不再同步清空 `songs/visiblePaths/loadedCount/totalCount`；请求发出后保留旧列表。
  - 成功响应（seq 校验通过）：用新页**整体替换** `songs`/`visiblePaths`，`loadedCount = 新页条数`，`totalCount` 取 X-Total-Count（NaN 时取页条数），照常填 `songCache`，状态文案逻辑不变。
  - 失败：保留旧列表，照旧设置 `loadError` 与状态文案。
  - `append=true` 分支行为完全不变。
- [x] **3. 重新构建**：`cd web && npm run build` 验证构建通过；然后 `BUILD_WEB=1 ./build.sh` 重新打包 fpk（默认链路会复用已入库 webdist，必须带 BUILD_WEB=1 才会重编前端）。
- [x] **4. 手工验证**（见下）。

## Verification（验证方式）

1. `npm run build` 无报错。
2. **主场景**：搜索框输入关键词 → 回车 → 结果出现 → 点击任意卡片播放按钮 → 播放器正常打开该歌曲，列表**不再**二次刷新（刷新按钮不再转圈、状态栏不再重复"已显示 x/y"）。
3. **失焦搜索场景**：输入关键词不按回车，直接点击播放按钮 → blur 触发一次合法重载（query 确实变了），旧列表保留期间点击仍能落到卡片上（加固生效），歌曲可播放且列表显示搜索结果。
4. **回归**：排序/筛选切换仍正常重载并保持选中歌曲定位；连续两次回车仍重载两次（显式操作不去重，属预期）；清空搜索按钮、Esc 清空仍触发重载；回收站/飞牛音乐弹窗的搜索不受影响（它们用防抖 @input，不走 @change）。
5. 打包后的 fpk 安装到飞牛系统实测主场景。

## 备注

- 步骤 2 属于加固，即使只做步骤 1 也能解决本次上报的现象；若只想最小改动可先只做步骤 1。
- 该 `@change` 语义是从旧版 web.go 单文件 JS（js:7893-7900）照抄来的，旧版同样存在此缺陷，本次一并修复。