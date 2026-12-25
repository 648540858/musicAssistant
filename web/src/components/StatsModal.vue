<script setup>
// 曲库统计弹窗（原 web.go renderStatsModal/showStatsSongs/statLoadSongs js:6026-6226 的组件化）。
// DOM 类名照抄：stats-grid/stats-top-grid/stat-card/stat-charts/stat-donut/stat-chart-*/
// stat-missing-list/stat-missing-row/stat-bar/stat-list-head/stat-pager/stat-song-row（global.css .stat-*）。
// 图表动画照抄 animateStatsCharts：环形图 rAF 800ms ease-out，进度条双 rAF 置宽（CSS transition .75s）。
import { computed, ref, watch, onBeforeUnmount } from 'vue'
import ModalShell from './ModalShell.vue'
import Loading from './Loading.vue'
import { useStatsStore, statMetaDefs, statPct, statBarColor, cntForStat } from '../stores/stats.js'
import { fmtBytes } from '../utils/format.js'
import { usePlayerStore } from '../stores/player.js'

const store = useStatsStore()
const playerStore = usePlayerStore()
const emit = defineEmits(['play', 'edit'])

// 概览数据（lastStatsData 存在时渲染）
const j = computed(() => store.lastStatsData)
const total = computed(() => (j.value && j.value.total) || 0)

// 元数据完整度行（statMetaDefs 照抄）
const missingRows = computed(() => {
  const out = []
  for (const [f, label, missKey] of statMetaDefs) {
    const miss = cntForStat(j.value, missKey)
    const have = Math.max(0, total.value - miss)
    const pct = statPct(have, total.value)
    out.push({ key: 'missing:' + f, label, have, pct, color: statBarColor(pct) })
  }
  return out
})

// 格式分布行（j.formats 照抄）
const formatRows = computed(() => {
  const fmts = (j.value && j.value.formats) || []
  return fmts.map((f) => ({
    key: 'format:' + (f.format || ''),
    label: String(f.format || '').toUpperCase(),
    count: f.count || 0,
    pct: statPct(f.count || 0, total.value),
  }))
})

// 进度条目标宽度（元数据行 + 格式行；初始 0，双 rAF 后置目标，照抄原 data-width 动画）
const barTargets = computed(() => [
  ...missingRows.value.map((r) => r.pct),
  ...formatRows.value.map((r) => r.pct),
])
const barWidths = ref([])

// 环形图动画中间值 [歌词, 封面]（照抄 animateStatsCharts 的 ease-out cubic 800ms）
const donutPcts = ref([0, 0])
const animDone = ref(false)
let rafId = null

function animateCharts() {
  if (rafId) { cancelAnimationFrame(rafId); rafId = null }
  const data = j.value
  if (!data) return
  const t = data.total || 0
  const targets = [statPct(data.withLyrics || 0, t), statPct(data.withCover || 0, t)]
  animDone.value = false
  // 进度条：先置 0，双 rAF 后置目标（CSS transition 产生动画）
  barWidths.value = barTargets.value.map(() => 0)
  requestAnimationFrame(() => {
    requestAnimationFrame(() => { barWidths.value = barTargets.value.slice() })
  })
  // 环形图：rAF 步进
  let start = null
  const dur = 800
  function step(ts) {
    if (start === null) start = ts
    const p = Math.min(1, (ts - start) / dur)
    const ease = 1 - Math.pow(1 - p, 3)
    donutPcts.value = targets.map((x) => x * ease)
    if (p < 1) { rafId = requestAnimationFrame(step) }
    else {
      rafId = null
      animDone.value = true
      donutPcts.value = targets.slice()
    }
  }
  rafId = requestAnimationFrame(step)
}

// 环形图展示文案：动画中取整（照抄），结束后 1 位小数（照抄）
function donutText(i) {
  const v = donutPcts.value[i] || 0
  return animDone.value ? (Math.round(v * 10) / 10) + '%' : Math.round(v) + '%'
}

// 环形图背景（照抄 conic-gradient(color deg, var(--panel-deep) deg 360deg)）
function donutBg(i, color) {
  const deg = Math.round((donutPcts.value[i] || 0) * 3.6)
  return 'conic-gradient(' + color + ' ' + deg + 'deg, var(--panel-deep) ' + deg + 'deg 360deg)'
}

// 明细行 meta（store.songMeta 照抄逻辑）
function rowMeta(s) {
  return store.songMeta(s)
}

watch(() => [store.lastStatsData, store.view], () => {
  if (store.view === 'overview' && store.lastStatsData) animateCharts()
}, { deep: false })

onBeforeUnmount(() => {
  if (rafId) cancelAnimationFrame(rafId)
})
</script>

<template>
  <ModalShell :open="store.statOpen" :title="store.modalTitle" @close="store.close()">
    <template #body>
      <!-- 概览加载/失败（原 openStats 的 loadingHtml / warn） -->
      <template v-if="store.statsLoading">
        <Loading text="统计中..." />
      </template>
      <template v-else-if="store.statsError">
        <div class="warn">{{ store.statsError }}</div>
        <div class="modal-actions"><button :disabled="store.statsLoading" :aria-busy="store.statsLoading" @click="store.openStats()"><span v-if="store.statsLoading" class="ma-spinner"></span> 重试</button></div>
      </template>
      <template v-else-if="!store.lastStatsData">
        <Loading text="统计中..." />
      </template>

      <!-- 概览区（renderStatsModal 照抄） -->
      <template v-else-if="store.view === 'overview'">
        <div class="stats-grid stats-top-grid">
          <div class="stat-card clickable" title="点击查看对应歌曲列表" @click="store.showStatsSongs('all')">
            <div class="num">{{ total }}</div><div class="lbl">歌曲总数</div>
          </div>
          <div class="stat-card clickable" title="点击查看对应歌曲列表" @click="store.showStatsSongs('all')">
            <div class="num">{{ fmtBytes((j && j.totalSize) || 0) }}</div><div class="lbl">文件总大小</div>
          </div>
          <div class="stat-card clickable" title="点击查看对应歌曲列表" @click="store.showStatsSongs('large')">
            <div class="num" style="color:#f0a04b">{{ (j && j.largeFiles) || 0 }}</div><div class="lbl">超过 50MB 的大文件</div>
          </div>
          <div class="stat-card clickable" title="点击查看对应歌曲列表" @click="store.showStatsSongs('short')">
            <div class="num" style="color:#e06c75">{{ (j && j.shortDuration) || 0 }}</div><div class="lbl">时长小于 1 分钟</div>
          </div>
        </div>

        <div class="stat-charts">
          <div class="stat-chart-panel" @click="store.showStatsSongs('missing:lyrics')">
            <div class="stat-donut" :style="{ background: donutBg(0, '#6b8cff') }"><span class="pct">{{ donutText(0) }}</span></div>
            <div class="stat-chart-info">
              <div class="stat-chart-title">歌词完整度</div>
              <div class="stat-chart-line"><span class="stat-chart-dot" style="background:#6b8cff"></span>有歌词 {{ (j && j.withLyrics) || 0 }} / {{ total }} 首</div>
              <div class="stat-chart-line"><span class="stat-chart-dot" style="background:var(--muted)"></span>缺歌词 {{ (j && j.missingLyrics) || 0 }} 首</div>
            </div>
          </div>
          <div class="stat-chart-panel" @click="store.showStatsSongs('missing:cover')">
            <div class="stat-donut" :style="{ background: donutBg(1, '#a46cf5') }"><span class="pct">{{ donutText(1) }}</span></div>
            <div class="stat-chart-info">
              <div class="stat-chart-title">封面完整度</div>
              <div class="stat-chart-line"><span class="stat-chart-dot" style="background:#a46cf5"></span>有封面 {{ (j && j.withCover) || 0 }} / {{ total }} 首</div>
              <div class="stat-chart-line"><span class="stat-chart-dot" style="background:var(--muted)"></span>缺封面 {{ (j && j.missingCover) || 0 }} 首</div>
            </div>
          </div>
        </div>

        <div class="stat-section-title">元数据完整度（点击查看缺失该元数据的歌曲）</div>
        <div class="stat-missing-list">
          <div v-for="(r, i) in missingRows" :key="r.key" class="stat-missing-row" @click="store.showStatsSongs(r.key)">
            <div class="stat-missing-head"><span>{{ r.label }}</span><span>{{ r.have }} / {{ total }} 首 · {{ r.pct }}%</span></div>
            <div class="stat-bar"><span :style="{ width: (barWidths[i] || 0) + '%', background: r.color }"></span></div>
          </div>
        </div>

        <template v-if="formatRows.length">
          <div class="stat-section-title">格式分布（点击查看歌曲）</div>
          <div class="stat-missing-list">
            <div v-for="(r, i) in formatRows" :key="r.key" class="stat-missing-row" @click="store.showStatsSongs(r.key)">
              <div class="stat-missing-head"><span>{{ r.label }}</span><span>{{ r.count }} 首 · {{ r.pct }}%</span></div>
              <div class="stat-bar"><span :style="{ width: (barWidths[missingRows.length + i] || 0) + '%', background: '#4d86d8' }"></span></div>
            </div>
          </div>
        </template>
      </template>

      <!-- 明细列表区（showStatsSongs/statLoadSongs 照抄） -->
      <template v-else>
        <div class="stat-list-head">
          <button :disabled="store.statsLoading" @click="store.backToOverview()"><span v-if="store.statsLoading" class="ma-spinner"></span><i v-else class="iconfont ri-arrow-left-line"></i> 返回统计</button>
          <div class="stat-list-title">{{ store.filterLabel }}</div>
          <span class="muted">{{ store.statListInfo }}</span>
          <button title="重新加载当前页" :disabled="store.statListLoading" :aria-busy="store.statListLoading" @click="store.refreshList()"><span v-if="store.statListLoading" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> 刷新</button>
        </div>
        <div class="hist-toolbar stat-pager">
          <button type="button" :disabled="store.statListPage <= 1 || store.statListLoading" @click="store.prevPage()"><i class="iconfont ri-arrow-left-line"></i> 上一页</button>
          <span class="muted" style="font-size:12px">{{ store.statPageInfo }}</span>
          <button type="button" :disabled="store.statListPage >= store.totalPages || store.statListLoading" @click="store.nextPage()">下一页 <i class="iconfont ri-arrow-left-line fn-icon-flip"></i></button>
        </div>
        <div class="items">
          <Loading v-if="store.statListLoading" text="加载中..." />
          <div v-else-if="store.statListError" class="warn">{{ store.statListError }}</div>
          <div v-else-if="!store.statListSongs.length" class="muted">没有符合条件的歌曲</div>
          <template v-else>
            <div v-for="s in store.statListSongs" :key="s.path" class="stat-song-row">
              <div class="stat-song-main">
                <div class="stat-song-title">{{ s.title || '(无标题)' }}</div>
                <div class="stat-song-meta">{{ rowMeta(s) }}<br>{{ s.path || '' }}</div>
              </div>
              <div class="stat-song-actions">
                <button :disabled="playerStore.openingPath === (s.path || '')" :aria-busy="playerStore.openingPath === (s.path || '')" @click="emit('play', s.path || '')"><span v-if="playerStore.openingPath === (s.path || '')" class="ma-spinner"></span><i v-else class="iconfont ri-play-fill"></i> 播放</button>
                <button @click="emit('edit', s.path || '')"><i class="iconfont ri-edit-line"></i> 编辑</button>
              </div>
            </div>
          </template>
        </div>
      </template>
    </template>
  </ModalShell>
</template>