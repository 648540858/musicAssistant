<script setup>
// 工具栏（.toolbar + #scanProgress 照抄 body() 区段；扫描逻辑移植 doScan/updateScanProgress/cancelScan js:5930-5995）。
// 扫描：启动（原前端用 GET /api/scan，后端无 method 校验，照抄）→ usePoll 每 800ms 轮询 GET /api/scanStatus
//（{running,stats,error,songs,files,total,current,phase,cancelling}）→ 进度条 phase 文案 + pct + fill 宽度。
// 其余按钮 emit 事件（对应弹窗属后续移植域）。
import { ref } from 'vue'
import { api, json } from '../api/client.js'
import { usePoll } from '../composables/usePoll.js'
import { useSongsStore } from '../stores/songs.js'
import { setStatus } from '../composables/useToast.js'

const emit = defineEmits(['batch', 'organize', 'tools', 'lowquality', 'fn', 'stats', 'trash', 'settings'])
const store = useSongsStore()

const scanRunning = ref(false)
const cancelBusy = ref(false)
const scanVisible = ref(false)
const scanPhase = ref('')
const scanPct = ref('')
const fillWidth = ref('0%')
const fillIndeterminate = ref(false)
let lastPhase = ''

// 轮询间隔 800ms（照抄原 setInterval）；失败重试 1 次后终止（原实现单次失败即清理并报错）
const poll = usePoll({ interval: 800, maxRetries: 1 })

function resetScanProgress() {
  lastPhase = ''
  fillIndeterminate.value = false
  fillWidth.value = '0%'
  scanPhase.value = ''
  scanPct.value = ''
}

// 原 updateScanProgress（js:5964 附近）：phase 变化时进度重新从 0 开始；total 未知时用 indeterminate 动画
function updateScanProgress(j) {
  const phase = String(j.phase || '')
  if (phase !== lastPhase) {
    lastPhase = phase
    fillIndeterminate.value = false
    fillWidth.value = '0%'
  }
  scanPhase.value = phase || '准备扫描'
  const total = Number(j.total || 0)
  const done = Number(j.files || 0)
  if (total > 0) {
    const pct = Math.max(0, Math.min(100, Math.round((done / total) * 100)))
    scanPct.value = pct + '%'
    fillIndeterminate.value = false
    fillWidth.value = pct + '%'
  } else {
    scanPct.value = ''
    fillWidth.value = '40%'
    fillIndeterminate.value = true
  }
}

function finishScanUI() {
  scanVisible.value = false
  scanRunning.value = false
  poll.stop()
}

// 原扫描完成文案照抄（含 stats 各计数与"未找到音频文件"提示）
function finishScan(res) {
  finishScanUI()
  if (res && res.error) {
    setStatus('扫描状态获取失败: ' + res.error)
    return
  }
  const j = res && res.data
  if (!j) return
  if (j.error) {
    setStatus('扫描结束: ' + j.error)
    return
  }
  const st = j.stats || {}
  let msg = '扫描完成: 共 ' + (j.songs || 0) + ' 条（扫描文件 ' + (st.total || 0) + '，新增 ' + (st.added || 0) + '，更新 ' + (st.updated || 0) + '，未变 ' + (st.unchanged || 0) + '，移除 ' + (st.removed || 0) + '）'
  if ((j.songs || 0) === 0 && (st.total || 0) === 0) {
    msg += '\n未找到音频文件，请检查音乐库路径是否正确、应用是否已获得该目录读写权限。'
  }
  setStatus(msg)
  store.reload() // 原实现还调 loadArtistStats()（歌手侧栏域，后续移植）
}

function doScan() {
  scanRunning.value = true
  scanVisible.value = true
  resetScanProgress()
  setStatus('')
  api('/api/scan').then(json).then(() => {
    poll.start(
      () => api('/api/scanStatus').then(json).then((j) => ({ done: !j.running, data: j })),
      {
        onResult: (res) => updateScanProgress(res.data),
        onDone: (res) => finishScan(res),
        onFail: () => {},
      }
    )
  }).catch((e) => {
    finishScanUI()
    setStatus('扫描失败: ' + ((e && e.message) || e))
  })
}

// 原 cancelScan：取消文案三条照抄
function cancelScan() {
  if (cancelBusy.value) return
  cancelBusy.value = true
  setStatus('正在取消扫描...')
  api('/api/scanCancel').then(json).then((j) => {
    if (!j.cancelling) setStatus('当前没有正在运行的扫描')
  }).catch((e) => {
    setStatus('取消扫描失败: ' + ((e && e.message) || e))
  }).finally(() => {
    cancelBusy.value = false
  })
}
</script>

<template>
  <div class="toolbar">
    <button id="scanBtn" type="button" title="增量扫描音乐库" :disabled="scanRunning" :aria-busy="scanRunning" @click="doScan"><span v-if="scanRunning" class="ma-spinner"></span><i v-else class="iconfont ri-refresh-line"></i> {{ scanRunning ? '扫描中...' : '扫描更新' }}</button>
    <button id="cancelScanBtn" type="button" class="red" :class="{ hidden: !scanRunning }" :disabled="cancelBusy" :aria-busy="cancelBusy" title="取消当前扫描" @click="cancelScan"><span v-if="cancelBusy" class="ma-spinner"></span> {{ cancelBusy ? '取消中...' : '取消扫描' }}</button>
    <button id="batchBtn" type="button" title="按勾选的标签增量补充缺失字段" @click="emit('batch')"><i class="iconfont ri-price-tag-3-line"></i> 刮削元数据</button>
    <button id="organizeBtn" type="button" title="按模板整理目录" @click="emit('organize')"><i class="iconfont ri-folder-settings-line"></i> 整理归档</button>
    <button id="toolsBtn" type="button" title="检测重复歌曲与重复专辑" @click="emit('tools')"><i class="iconfont ri-file-copy-2-line"></i> 重复检测</button>
    <button id="lowQualityBtn" type="button" title="识别低质音频（DJ版、串烧、低码率、短时长等）" @click="emit('lowquality')"><i class="iconfont ri-volume-down-line"></i> 低质清理</button>
    <button id="fnPlaylistBtn" type="button" title="打开飞牛音乐（歌单与收藏）" @click="emit('fn')"><i class="iconfont ri-music-2-fill"></i> 飞牛音乐</button>
    <button id="statsBtn" type="button" title="查看曲库统计" @click="emit('stats')"><i class="iconfont ri-bar-chart-box-line"></i> 曲库统计</button>
    <button id="trashBtn" type="button" title="回收站（查看 / 搜索 / 播放已删除的文件）" @click="emit('trash')"><i class="iconfont ri-delete-bin-line"></i> 回收站</button>
    <button id="settingsBtn" type="button" title="设置" @click="emit('settings')"><i class="iconfont ri-settings-3-line"></i> 设置</button>
  </div>
  <div id="scanProgress" class="scan-progress" :class="{ hidden: !scanVisible }">
    <div class="scan-progress-info">
      <span id="scanProgressPhase" class="scan-progress-phase">{{ scanPhase }}</span>
      <span id="scanProgressPct" class="scan-progress-pct">{{ scanPct }}</span>
    </div>
    <div class="scan-progress-track">
      <div id="scanProgressFill" class="scan-progress-fill" :class="{ indeterminate: fillIndeterminate }" :style="{ width: fillWidth }"></div>
    </div>
  </div>
</template>
