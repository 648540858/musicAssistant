<script setup>
// 重复检测弹窗（照抄 openTools/renderDupSummary/renderDupDetail/dupTrackCardHtml/dupAlbumCardHtml
// web.go:6865-7400 的 DOM/类名/文案）。概览（stats grid）⇄ 明细（track/album 分组卡片）切换、
// 滚动到底自动加载下一页、勾选批量移入回收站、逐首删除/播放。
import { ref, computed, watch, onBeforeUnmount, nextTick } from 'vue'
import ModalShell from './ModalShell.vue'
import { useDuplicatesStore } from '../stores/duplicates.js'
import { usePlayerStore } from '../stores/player.js'
import { fmtBytes, fmtAudioTime } from '../utils/format.js'

const emit = defineEmits(['close', 'play'])

const store = useDuplicatesStore()
const playerStore = usePlayerStore()

const FIELD_LABELS = ['标题', '歌手', '专辑', '年份', '曲目号', '碟号', '格式', '码率', '采样率', '位深', '大小', '时长']

// 单首歌曲的 12 列字段值（照抄 dupTrackCardHtml 的列构造）
function trackSongVals(s) {
  return [
    s.title,
    s.artist,
    s.album,
    s.year,
    s.track,
    s.disc,
    String(s.format || '').toUpperCase(),
    s.bitrate_kbps ? s.bitrate_kbps + 'kbps' : '-',
    s.sample_rate ? s.sample_rate / 1000 + 'kHz' : '-',
    s.bit_depth ? s.bit_depth + 'bit' : '-',
    fmtBytes(s.size),
    fmtAudioTime(Number(s.duration) || 0),
  ]
}

// dupFieldHtml 的值语义：null/空 → '-'
function fieldText(v) {
  return v == null || v === '' ? '-' : String(v)
}

// 重复歌曲组卡片数据（照抄 dupTrackCardHtml：diff 标记 + badges + keep/recDelete）
function trackCard(g) {
  const songs = g.songs || []
  const cols = Array.from({ length: 12 }, (_, i) => songs.map((s) => trackSongVals(s)[i]))
  const diff = cols.map((c) => store.dupHasDiff(c))
  const metaNames = []
  if (diff[0]) metaNames.push('标题')
  if (diff[1]) metaNames.push('歌手')
  if (diff[2]) metaNames.push('专辑')
  if (diff[3]) metaNames.push('年份')
  if (diff[4]) metaNames.push('曲目号')
  if (diff[5]) metaNames.push('碟号')
  const badges = []
  if (metaNames.length) badges.push({ cls: 'dup-diff-badge', text: '元数据不同: ' + metaNames.join('、') })
  if (diff[6]) badges.push({ cls: 'dup-diff-badge', text: '格式不同' })
  if (diff[10]) badges.push({ cls: 'dup-diff-badge', text: '大小不同' })
  if (diff[11]) badges.push({ cls: 'dup-diff-badge', text: '时长不同' })
  if (diff[7] || diff[8] || diff[9]) badges.push({ cls: 'dup-diff-badge', text: '质量信息不同' })
  if (!badges.length) badges.push({ cls: 'dup-diff-badge same', text: '属性一致' })
  const keepPath = g.keep || ''
  const recDelete = {}
  for (const d of g.delete || []) if (d) recDelete[d] = true
  return {
    title: (songs[0] || {}).title || '',
    artist: (songs[0] || {}).artist || '',
    count: songs.length,
    badges,
    rows: songs.map((s) => ({
      path: s.path || '',
      checked: !!recDelete[s.path || ''],
      keep: !!(s.path && s.path === keepPath),
      fields: trackSongVals(s).map((v, i) => ({ label: FIELD_LABELS[i], text: fieldText(v), diff: diff[i] })),
    })),
  }
}

// 疑似同曲不同版本组（指纹判定为不同录音，不产生删除推荐，不参与批量移入回收站）
function versionCard(g) {
  const songs = g.songs || []
  return {
    key: g.key || '',
    count: songs.length,
    reason: g.reason || '',
    rows: songs.map((s) => ({
      path: s.path || '',
      title: s.title || '',
      artist: s.artist || '',
      label: s.version_label || '',
      cluster: s.cluster || 0,
      score: s.fingerprint_score != null && s.fingerprint_score !== '' ? Number(s.fingerprint_score).toFixed(3) : '',
      fields: trackSongVals(s).map((v, i) => ({ label: FIELD_LABELS[i], text: fieldText(v) })),
    })),
  }
}

// 重复专辑组卡片数据（照抄 dupAlbumCardHtml）
function albumCard(g) {
  const songs = g.songs || []
  const keepDir = g.keep_dir || ''
  const arec = {}
  for (const d of g.delete || []) if (d) arec[d] = true
  return {
    key: g.key || '',
    count: songs.length,
    keepDir,
    rows: songs.map((s) => ({
      path: s.path || '',
      title: s.title || '',
      checked: !!arec[s.path || ''],
      inKeep: !!(s.path && keepDir && s.path.indexOf(keepDir + '/') === 0),
    })),
  }
}

// ---- 明细分组累积（原 DOM append 式；Vue 维护累积列表 + 勾选集合）----
const renderedGroups = ref([])
const checkedPaths = ref(new Set())
const trackLegendShown = ref(false)
const albumLegendShown = ref(false)

function rebuildChecked() {
  const s = new Set()
  for (const g of renderedGroups.value) {
    for (const d of g.delete || []) if (d) s.add(d)
  }
  checkedPaths.value = s
}

function syncLegendFlags() {
  trackLegendShown.value = renderedGroups.value.some((g) => g.kind === 'track')
  albumLegendShown.value = renderedGroups.value.some((g) => g.kind === 'album')
  store.trackLegendRendered = trackLegendShown.value
  store.albumLegendRendered = albumLegendShown.value
}

watch(() => store.detail, (d) => {
  if (!d) {
    renderedGroups.value = []
    checkedPaths.value = new Set()
    trackLegendShown.value = false
    albumLegendShown.value = false
    return
  }
  const gs = d.groups || []
  if (d.page === 1 || !renderedGroups.value.length) renderedGroups.value = gs.slice()
  else renderedGroups.value.push(...gs)
  rebuildChecked()
  syncLegendFlags()
})

function toggleCheck(path) {
  const s = new Set(checkedPaths.value)
  if (s.has(path)) s.delete(path)
  else s.add(path)
  checkedPaths.value = s
}

// 保护集合（照抄 deleteSelectedDuplicates：dupDetail.groups——追加模式下原代码也只取最后一页，语义一致）
const protectedPaths = computed(() => store.dupProtectedPathsFromGroups(renderedGroups.value.slice(-50)))

const deleteBtnCount = computed(() => {
  let n = 0
  for (const p of checkedPaths.value) if (!protectedPaths.value[p]) n++
  return n
})

const trackCards = computed(() => renderedGroups.value.filter((g) => g.kind === 'track').map(trackCard))
const versionCards = computed(() => renderedGroups.value.filter((g) => g.kind === 'version').map(versionCard))
const albumCards = computed(() => renderedGroups.value.filter((g) => g.kind === 'album').map(albumCard))

const summaryStats = computed(() => {
  const s = (store.summary && store.summary.summary) || {}
  return [
    [s.track_groups || 0, '重复歌曲组'],
    [s.track_songs || 0, '涉及歌曲'],
    [s.track_delete || 0, '歌曲建议删除'],
    [fmtBytes(s.track_delete_size || 0), '歌曲可释放'],
    [s.version_groups || 0, '疑似版本组'],
    [s.version_songs || 0, '版本涉及歌曲'],
    [s.album_groups || 0, '重复专辑组'],
    [s.album_songs || 0, '专辑涉及歌曲'],
    [s.album_delete || 0, '专辑建议删除'],
    [fmtBytes(s.album_delete_size || 0), '专辑可释放'],
  ]
})

const summaryHasGroups = computed(() => {
  const s = (store.summary && store.summary.summary) || {}
  return !!(s.track_groups || s.album_groups || s.version_groups)
})

// ---- 滚动到底自动加载下一页（照抄 dupBindAutoScroll js:7190）----
const contentRef = ref(null)
let scrollEl = null
let scrollHandler = null

function bindAutoScroll() {
  const root = contentRef.value
  if (!root) return
  scrollEl = root.parentElement // .modal-body
  if (!scrollEl) return
  scrollHandler = () => {
    if (store.viewMode !== 'detail' || !store.detail || store.autoLoading) return
    if (store.detailLoadedPages >= store.totalPages) return
    if (scrollEl.scrollTop + scrollEl.clientHeight >= scrollEl.scrollHeight - 160) store.loadMoreDetail()
  }
  scrollEl.addEventListener('scroll', scrollHandler)
}
function unbindAutoScroll() {
  if (scrollEl && scrollHandler) scrollEl.removeEventListener('scroll', scrollHandler)
  scrollEl = null
  scrollHandler = null
}

watch(() => store.modalOpen, (v) => {
  if (v) nextTick(bindAutoScroll)
  else unbindAutoScroll()
})
onBeforeUnmount(unbindAutoScroll)

function onPlay(path) {
  emit('play', path)
}
</script>

<template>
  <ModalShell :open="store.modalOpen" title="重复检测" box-class="modal-wide" @close="store.close(); emit('close')">
    <template #body>
      <div id="toolsResult" class="items" ref="contentRef">
        <!-- 删除进度条（照抄 dupDeleteProgressStart：插入 toolsResult 顶部） -->
        <div v-if="store.deleteBarVisible" id="dupDeleteProgress" class="bt-progress-wrap" style="margin:0 0 10px">
          <div style="display:flex;align-items:center;gap:8px">
            <div class="bt-progressbar" style="flex:1"><span id="dupDeleteProgressFill" class="bt-progressfill" :style="{ width: store.deletePct + '%' }"></span></div>
            <span id="dupDeleteProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.deletePct }}%</span>
          </div>
          <div id="dupDeleteProgressInfo" class="muted" style="font-size:12px;margin-top:6px">{{ store.deleteInfo }}</div>
        </div>

        <!-- 检测失败（照抄：warn 框替换内容区） -->
        <div v-if="store.detectError" class="warn">检测失败: {{ store.detectError }}</div>

        <!-- 检测中（照抄 dupProgressHtml） -->
        <div v-else-if="store.detecting" class="bt-progress-wrap">
          <div style="display:flex;align-items:center;gap:8px">
            <div class="bt-progressbar" style="flex:1"><span id="dupProgressFill" class="bt-progressfill" :style="{ width: store.detectPct + '%' }"></span></div>
            <span id="dupProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">{{ store.detectPct }}%</span>
          </div>
          <div id="dupProgressInfo" class="muted" style="font-size:12px;margin-top:6px">{{ store.detectInfo }}</div>
        </div>

        <!-- 概览（照抄 renderDupSummary） -->
        <template v-else-if="store.viewMode === 'summary'">
          <div v-if="!store.summary" class="fn-empty" style="margin-top:10px">尚未检测</div>
          <template v-else>
            <div class="dup-toolbar">
              <button class="primary" id="dupDetailBtn" title="查看重复歌曲与重复专辑明细" :disabled="store.detailBusy" :aria-busy="store.detailBusy" @click="store.loadDetailPage()"><span v-if="store.detailBusy" class="ma-spinner"></span><i v-else class="iconfont ri-eye-line"></i> {{ store.detailBusy ? '加载中...' : '查看详情' }}</button>
              <button v-if="store.recommendedDelete" class="danger" id="dupDeleteAllBtn" title="将全部建议删除的重复文件批量移入回收站" :disabled="store.deleteAllBusy" @click="store.deleteAllFromSummary()">
                <span v-if="store.deleteAllBusy" class="ma-spinner"></span>
                <template v-else><i class="iconfont ri-delete-bin-line"></i></template>
                {{ store.deleteAllBusy ? ' 正在移入...' : ' 移入回收站 (' + store.recommendedDelete + ')' }}
              </button>
              <button id="dupRefreshBtn" title="重新检测" :disabled="store.detecting" :aria-busy="store.detecting" @click="store.refresh()"><span v-if="store.detecting" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> {{ store.detecting ? '检测中...' : '刷新' }}</button>
              <span class="muted">已按「{{ store.priorityLabel(store.summary && store.summary.priority) }}」策略智能预选建议保留项</span>
            </div>
            <div v-if="!summaryHasGroups" class="fn-empty" style="margin-top:10px">没有检测到重复歌曲</div>
            <template v-else>
              <div class="dup-stats-grid">
                <div v-for="(st, i) in summaryStats" :key="i" class="dup-stat">
                  <div class="dup-stat-num">{{ st[0] }}</div>
                  <div class="dup-stat-cap">{{ st[1] }}</div>
                </div>
              </div>
              <div class="muted" style="margin-top:2px">点击「查看详情」对比每首文件的元数据 / 格式 / 码率 / 大小 / 时长，可逐首播放或删除（明细分页展示）；「移入回收站」会一次性处理全部建议删除项；删除后移入回收站，可在操作历史中撤销。</div>
            </template>
          </template>
        </template>

        <!-- 明细（照抄 renderDupDetail/dupTrackCardHtml/dupAlbumCardHtml） -->
        <template v-else>
          <div class="dup-toolbar">
            <button id="dupBackBtn" title="回到统计概览" @click="store.backToSummary()"><i class="iconfont ri-arrow-left-line"></i> 返回统计</button>
            <button id="dupRefreshBtn" title="重新检测" :disabled="store.detecting" :aria-busy="store.detecting" @click="store.refresh()"><span v-if="store.detecting" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> {{ store.detecting ? '检测中...' : '刷新' }}</button>
            <span class="muted" id="dupPageInfo">已加载 {{ store.detailLoadedPages }} / {{ store.totalPages }} 页 · 共 {{ (store.detail && store.detail.total) || 0 }} 组（滚动到底部自动加载下一页）</span>
          </div>
          <div class="dup-toolbar">
            <span class="muted">重复歌曲组: {{ (store.detail && store.detail.track_total) || 0 }}，疑似版本组: {{ (store.detail && store.detail.version_total) || 0 }}，重复专辑组: {{ (store.detail && store.detail.album_total) || 0 }}（按「{{ store.priorityLabel(store.detail && store.detail.priority) }}」策略预选；勾选后移入回收站，可在操作历史中撤销；疑似版本组不会自动推荐删除）</span>
          </div>
          <div v-if="!(store.detail && store.detail.total)" class="fn-empty" style="margin-top:10px">没有检测到重复歌曲</div>

          <!-- 图例区（照抄 dupTrackLegendHtml/dupAlbumLegendHtml 常量内容） -->
          <div v-if="trackLegendShown" class="modal-actions" style="margin:10px 0 6px">
            <button class="danger" id="deleteDupBtn" :disabled="deleteBtnCount === 0 || store.selectedDeleteBusy" @click="store.deleteSelectedPaths([...checkedPaths])">
              <span v-if="store.selectedDeleteBusy" class="ma-spinner"></span>
              <template v-else><i class="iconfont ri-delete-bin-line"></i></template>
              {{ store.selectedDeleteBusy ? ' 正在移入...' : ' 移入回收站 (' + deleteBtnCount + ')' }}
            </button>
            <span class="muted">对比元数据 / 格式 / 码率 / 采样率 / 位深 / 大小 / 时长，高亮项为不同项；「建议保留」为按当前策略推荐的保留文件，其余已预选，可手动调整；也可点每行的「删除」逐首移除</span>
          </div>
          <div v-if="versionCards.length" class="modal-actions" style="margin:10px 0 6px">
            <span class="muted">疑似同曲不同版本：音频指纹判定为不同录音（如现场版 / 录音室版），不自动推荐删除，也不参与批量移入回收站；可播放确认后手动删除</span>
          </div>
          <div v-if="albumLegendShown" class="modal-actions" style="margin:10px 0 6px">
            <span class="muted">重复专辑组：推荐保留歌曲最多的目录，其余目录文件已预选，可手动调整后移入回收站</span>
          </div>

          <!-- 分组卡片（按原顺序遍历，图例已单独置于顶部） -->
          <div v-for="(c, i) in trackCards" :key="'t' + i" class="item dup-group" :data-count="c.count">
            <div class="dup-group-head">
              <b class="dup-group-title">重复歌曲: {{ c.title }} - {{ c.artist }} ({{ c.count }})</b>
              <div class="dup-diff-badges">
                <span v-for="(bd, j) in c.badges" :key="j" :class="bd.cls">{{ bd.text }}</span>
              </div>
            </div>
            <div v-for="(r, k) in c.rows" :key="r.path" class="dup-row" :data-path="r.path">
              <label class="dup-check-wrap">
                <input type="checkbox" class="dup-check" :value="r.path" :checked="checkedPaths.has(r.path)" @change="toggleCheck(r.path)">
              </label>
              <div class="dup-main">
                <div class="dup-path">{{ r.path }}<span v-if="r.keep" class="dup-keep-badge">建议保留</span></div>
                <div class="dup-fields">
                  <span v-for="(f, fi) in r.fields" :key="fi" class="dup-field" :class="{ diff: f.diff }">
                    <span class="k">{{ f.label }}</span>
                    <span class="v">{{ f.text }}</span>
                  </span>
                </div>
              </div>
              <button class="dup-play-btn" title="播放" :disabled="playerStore.openingPath === r.path" :aria-busy="playerStore.openingPath === r.path" @click.stop="onPlay(r.path)"><span v-if="playerStore.openingPath === r.path" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放</button>
              <button class="dup-del-btn" title="移入回收站" :disabled="store.deleteBusyPath === r.path" @click.stop="store.deleteOne(r.path)">
                <span v-if="store.deleteBusyPath === r.path" class="ma-spinner"></span>
                <template v-else><i class="iconfont ri-delete-bin-line"></i></template>
                {{ store.deleteBusyPath === r.path ? ' 正在移入...' : ' 删除' }}
              </button>
            </div>
          </div>

          <div v-for="(c, i) in versionCards" :key="'v' + i" class="item dup-group dup-version-group" :data-count="c.count">
            <div class="dup-group-head">
              <b class="dup-group-title">疑似同曲不同版本: {{ (c.rows[0] && c.rows[0].title) || '' }} - {{ (c.rows[0] && c.rows[0].artist) || '' }} ({{ c.count }})</b>
              <div class="dup-diff-badges">
                <span class="dup-diff-badge">指纹校验</span>
                <span v-if="c.reason" class="dup-diff-badge">{{ c.reason }}</span>
              </div>
            </div>
            <div v-for="(r, k) in c.rows" :key="r.path" class="dup-row" :data-path="r.path">
              <div class="dup-main">
                <div class="dup-path">
                  <span v-if="r.label" class="dup-keep-badge">{{ r.label }}</span>
                  <span v-if="r.score" class="muted" style="margin-left:6px">相似度 {{ r.score }}</span>
                  <span style="margin-left:6px">{{ r.path }}</span>
                </div>
                <div class="dup-fields">
                  <span v-for="(f, fi) in r.fields" :key="fi" class="dup-field">
                    <span class="k">{{ f.label }}</span>
                    <span class="v">{{ f.text }}</span>
                  </span>
                </div>
              </div>
              <button class="dup-play-btn" title="播放" :disabled="playerStore.openingPath === r.path" :aria-busy="playerStore.openingPath === r.path" @click.stop="onPlay(r.path)"><span v-if="playerStore.openingPath === r.path" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放</button>
              <button class="dup-del-btn" title="移入回收站" :disabled="store.deleteBusyPath === r.path" @click.stop="store.deleteOne(r.path)">
                <span v-if="store.deleteBusyPath === r.path" class="ma-spinner"></span>
                <template v-else><i class="iconfont ri-delete-bin-line"></i></template>
                {{ store.deleteBusyPath === r.path ? ' 正在移入...' : ' 删除' }}
              </button>
            </div>
          </div>

          <div v-for="(c, i) in albumCards" :key="'a' + i" class="item dup-album-group">
            <div class="dup-group-head">
              <b class="dup-group-title">重复专辑: {{ c.key }} ({{ c.count }})</b>
              <span v-if="c.keepDir" class="dup-keep-badge">建议保留目录: {{ c.keepDir }}</span>
            </div>
            <div v-for="(r, k) in c.rows" :key="r.path" class="dup-album-row" :data-path="r.path">
              <label class="dup-check-wrap">
                <input type="checkbox" class="dup-check" :value="r.path" :checked="checkedPaths.has(r.path)" @change="toggleCheck(r.path)">
              </label>
              <span class="dup-album-text">{{ r.title }} · {{ r.path }}<span v-if="r.inKeep" class="dup-keep-badge">建议保留</span></span>
            </div>
          </div>

          <!-- 自动加载提示（照抄 dupLoadMoreDetail 的临时 tip） -->
          <div v-if="store.autoLoading" class="muted">正在加载更多…</div>
        </template>
      </div>
    </template>
  </ModalShell>
</template>