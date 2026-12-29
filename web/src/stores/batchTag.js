// 批量打标（增量刮削）store（原 openBatchTagModal/startIncrementalTagging js:6260-6533 移植）。
// API：GET /api/missingTags（可处理歌曲检查）、POST/GET /api/scrapeJob/start?params、
// GET /api/scrapeJob/status（轮询）、POST /api/scrapeJob/cancel。
// 范围语义照抄 currentListFilterState js:6298 / appendCurrentListFilterParams js:6327：
// scope=filtered 时把当前列表筛选（q/artist/filter/folder）拼入参数。
// folder 筛选属 folders.js 域（他人移植中），本 store 只取 songs.js 的 query/artistKey/filter。
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, json } from '../api/client.js'
import { useFolderStore } from './folders.js'
import { usePoll } from '../composables/usePoll.js'
import { appAlert } from '../composables/useDialog.js'
import { setStatus } from '../composables/useToast.js'
import { useSongsStore } from './songs.js'

// btFieldDefs 照抄 web.go:6260
export const btFieldDefs = [
  ['title', '歌名'],
  ['artist', '歌手'],
  ['album', '专辑'],
  ['year', '年份'],
  ['track', '曲目号'],
  ['disc', '碟号'],
  ['lyrics', '歌词'],
  ['cover', '封面'],
]

export function btFieldLabel(f) {
  for (const d of btFieldDefs) if (d[0] === f) return d[1]
  return f
}

export const useBatchTagStore = defineStore('batchTag', () => {
  const open = ref(false)

  // 表单状态（照抄默认值：全部字段勾选、scope=filtered、limit=0 全部、overwrite/skipComplete 勾选）
  const selectedFields = ref(btFieldDefs.map((d) => d[0]))
  const scope = ref('filtered')
  const limit = ref(0)
  const overwrite = ref(true)
  const skipComplete = ref(true)

  // 检查信息（btCheckInfo：className muted|warn + 文案）
  const checkInfoCls = ref('muted')
  const checkInfoText = ref('正在检查缺失的歌曲...')

  // 运行状态（照抄 scrapeJobActive + btSetRunningUI/btSetProgress/btFailed/btApplyJobDone）
  const jobActive = ref(false)
  const stopBtnHidden = ref(true)
  const stopping = ref(false) // 照抄 btStopBtn disabled+「正在停止...」
  const startDisabled = ref(false) // 照抄 start() 内 btn.disabled=true（请求期间）
  const starting = ref(false) // start API 请求中
  const progressVisible = ref(false)
  const progressPct = ref(0)
  const progressText = ref('')
  const resultVisible = ref(false)
  const resultText = ref('')
  const resultOk = ref(false) // true=ok 类，false=warn 类
  const poll = usePoll({ interval: 500, maxRetries: 10 }) // 照抄 pollScrapeJob 500ms + 重试上限
  const repairPoll = usePoll({ interval: 500, maxRetries: 10 })

  // 批量修复状态（刮削结束后后端返回的待修复歌曲）
  const needRepair = ref(0)
  const repairRunning = ref(false)
  const repairDone = ref(false)
  const repairTotal = ref(0)
  const repairProcessed = ref(0)
  const repairOK = ref(0)
  const repairErrors = ref(0)
  const repairCurrent = ref('')
  const repairLastError = ref('')
  const repairResultVisible = ref(false)
  const repairResultText = ref('')
  const repairResultOk = ref(true)

  const repairVisible = computed(() => repairRunning.value || repairDone.value || needRepair.value > 0)
  const repairDisabled = computed(() => repairRunning.value || needRepair.value <= 0)
  const repairInfoText = computed(() => {
    if (repairRunning.value) {
      const cur = repairCurrent.value ? '（' + repairCurrent.value.split(/[\\/]/).pop() + '）' : ''
      return '正在修复：' + repairProcessed.value + ' / ' + repairTotal.value + ' 首' + cur
    }
    if (repairDone.value && repairResultVisible.value) return repairResultText.value
    if (needRepair.value > 0) {
      return '发现 ' + needRepair.value + ' 首歌曲需要修复：文件容器无法写入标签，可重新封装为 FLAC 并写入本次刮削的元数据（原文件会备份到回收站）。'
    }
    return ''
  })
  const repairBtnText = computed(() => {
    if (repairRunning.value) return '修复中...'
    if (repairDone.value && needRepair.value > 0) return '重试修复 ' + needRepair.value + ' 首'
    return '修复 ' + needRepair.value + ' 首'
  })

  // ---- 筛选状态照抄（currentListFilterState js:6298 的 Vue 版）----
  function currentListFilterState() {
    const songsStore = useSongsStore()
    const q = String(songsStore.query || '').trim()
    const artist = songsStore.artistKey || ''
    const filter = songsStore.filter || ''
    // folder 照抄 currentFolderFilter（js:6303）：folders.js 为他人域，防御性读取
    let folder = ''
    try {
      const folderStore = useFolderStore()
      folder = String(folderStore.filter || '')
    } catch (e) { /* 文件夹 store 未就绪时视为无筛选 */ }
    return { q, artist, filter, folder }
  }

  // currentListFilterSummary 照抄 js:6306（artist chip 名称在 Vue 版由 songsStore.artistKey 代替）
  function currentListFilterSummary() {
    const f = currentListFilterState()
    const parts = []
    if (f.q) parts.push('搜索“' + f.q + '”')
    if (f.artist) {
      const an = f.artist === '__unknown__' ? '未知歌手' : f.artist
      parts.push('歌手：' + an)
    }
    if (f.filter) parts.push('筛选：' + f.filter)
    if (f.folder) parts.push('文件夹：' + f.folder)
    return parts
  }

  // appendCurrentListFilterParams 照抄 js:6327
  function appendCurrentListFilterParams(params) {
    const f = currentListFilterState()
    if (f.q) params.push('q=' + encodeURIComponent(f.q))
    if (f.artist) params.push('artist=' + encodeURIComponent(f.artist))
    if (f.filter) params.push('filter=' + encodeURIComponent(f.filter))
    if (f.folder) params.push('folder=' + encodeURIComponent(f.folder))
  }

  // renderBatchTagFilterInfo 照抄 js:6337
  function renderBatchTagFilterInfo() {
    const parts = currentListFilterSummary()
    if (scope.value === 'filtered') {
      if (parts.length) return '将仅处理当前列表筛选结果：' + parts.join('；')
      return '当前列表没有筛选条件，将处理全部曲库歌曲。'
    }
    if (parts.length) return '当前列表筛选条件：' + parts.join('；') + '（如需只处理这些歌曲，请在“处理范围”选择“当前列表筛选结果”）'
    return ''
  }

  function buildCheckParams(fields, ow, sc) {
    const params = [
      'fields=' + encodeURIComponent(fields.join(',')),
      'scope=' + encodeURIComponent(scope.value),
      'overwrite=' + (ow ? '1' : '0'),
      'skip_complete=' + (sc ? '1' : '0'),
    ]
    if (scope.value === 'filtered') appendCurrentListFilterParams(params)
    return params.join('&')
  }

  // updateBatchTagCheck 照抄 js:6354：GET /api/missingTags → btCheckInfo 文案
  async function refreshCheck() {
    const fields = selectedFields.value
    if (!fields.length) {
      checkInfoCls.value = 'warn'
      checkInfoText.value = '请至少选择一个要补充的标签'
      return
    }
    checkInfoCls.value = 'muted'
    checkInfoText.value = '正在检查可处理的歌曲...'
    try {
      const j = await api('/api/missingTags?' + buildCheckParams(fields, overwrite.value, skipComplete.value)).then((r) => json(r))
      if (jobActive.value) return
      const n = j.eligible_count !== undefined ? j.eligible_count : (j.missing_count || 0)
      let txt = '已选择 ' + fields.map(btFieldLabel).join('、') + '；'
      if (!overwrite.value && !skipComplete.value) {
        txt += '找到 ' + (j.missing_count || 0) + ' 首缺少所选标签的歌曲（范围内共 ' + (j.total_songs || 0) + ' 首）'
      } else if (!skipComplete.value) {
        txt += '范围内共 ' + (j.total_songs || 0) + ' 首，将全部处理（覆盖已有标签）'
      } else {
        txt += '找到 ' + n + ' 首缺少所选标签的歌曲' + (j.total_songs !== undefined ? '（范围内共 ' + j.total_songs + ' 首）' : '')
      }
      checkInfoCls.value = 'muted'
      checkInfoText.value = txt
    } catch (e) {
      if (jobActive.value) return
      checkInfoCls.value = 'warn'
      checkInfoText.value = '检查失败: ' + String((e && e.message) || e)
    }
  }

  // btSetProgress 照抄 js:6388
  function setProgress(cur, total, text) {
    const pct = total > 0 ? Math.max(0, Math.min(100, Math.round((cur / total) * 100))) : 0
    progressVisible.value = true
    progressPct.value = pct
    progressText.value = text || '已处理 ' + cur + ' / ' + total + '（' + pct + '%）'
  }

  // btSetRunningUI 照抄 js:6399
  function setRunningUI(running) {
    stopBtnHidden.value = !running
    jobActive.value = !!running
    startDisabled.value = !!running
    stopping.value = false
  }

  // btFailed 照抄 js:6409
  function jobFailed(msg) {
    setRunningUI(false)
    progressPct.value = 0
    progressText.value = '失败: ' + msg
    checkInfoCls.value = 'warn'
    checkInfoText.value = '刮削元数据失败: ' + msg
    setStatus('刮削元数据失败: ' + msg)
  }

  function syncRepairFromStatus(st) {
    if (!st) return
    needRepair.value = st.need_repair || 0
    repairTotal.value = st.repair_total || repairTotal.value
    repairProcessed.value = st.repair_processed || 0
    repairOK.value = st.repair_ok || 0
    repairErrors.value = st.repair_errors || 0
    repairCurrent.value = st.repair_current || ''
    repairLastError.value = st.repair_last_error || ''
  }

  function resetRepairState() {
    repairPoll.stop()
    needRepair.value = 0
    repairRunning.value = false
    repairDone.value = false
    repairTotal.value = 0
    repairProcessed.value = 0
    repairOK.value = 0
    repairErrors.value = 0
    repairCurrent.value = ''
    repairLastError.value = ''
    repairResultVisible.value = false
    repairResultText.value = ''
    repairResultOk.value = true
  }

  function applyRepairDone(st) {
    syncRepairFromStatus(st)
    repairRunning.value = false
    repairDone.value = true
    repairResultVisible.value = true
    const ok = st.repair_ok || 0
    const errs = st.repair_errors || 0
    const remain = st.need_repair || 0
    let msg = '修复完成：成功 ' + ok + ' 首'
    if (errs > 0) {
      repairResultOk.value = false
      msg += '，失败 ' + errs + ' 首'
      if (remain > 0) msg += '，仍有 ' + remain + ' 首需要修复'
      if (repairLastError.value) msg += '（最近错误：' + repairLastError.value + '）'
    } else {
      repairResultOk.value = true
      if (remain > 0) msg += '，仍有 ' + remain + ' 首需要修复'
    }
    repairResultText.value = msg
    setStatus(msg)
    if (ok > 0) {
      useSongsStore().reload()
      refreshCheck()
    }
  }

  function pollRepairJob() {
    repairPoll.start(
      () => api('/api/scrapeJob/status').then((r) => json(r)).then((st) => ({ done: false, data: st })),
      {
        onResult: (res) => {
          const st = res.data || {}
          syncRepairFromStatus(st)
          if (st.repair_running) {
            repairRunning.value = true
            repairDone.value = false
            repairResultVisible.value = false
            setStatus('刮削元数据：正在修复 ' + (st.repair_processed || 0) + ' / ' + (st.repair_total || 0))
            return
          }
          repairPoll.stop()
          applyRepairDone(st)
        },
        onDone: () => {
          repairPoll.stop()
          repairRunning.value = false
          repairDone.value = true
          repairResultOk.value = false
          repairResultVisible.value = true
          repairResultText.value = '修复状态轮询失败'
          setStatus('修复状态轮询失败')
        },
      }
    )
  }

  async function repairAll() {
    if (repairRunning.value) return
    if (needRepair.value <= 0) return
    repairResultVisible.value = false
    repairDone.value = false
    repairRunning.value = true
    repairProcessed.value = 0
    repairOK.value = 0
    repairErrors.value = 0
    repairCurrent.value = ''
    repairLastError.value = ''
    repairTotal.value = needRepair.value
    setStatus('刮削元数据：准备修复...')
    try {
      const j = await api('/api/scrapeJob/repair', { method: 'POST' }).then((r) => json(r))
      if (!j.started) {
        repairRunning.value = false
        needRepair.value = j.need_repair || 0
        if (needRepair.value === 0) {
          repairDone.value = true
          repairResultVisible.value = true
          repairResultOk.value = true
          repairResultText.value = '没有需要修复的歌曲'
        }
        return
      }
      repairTotal.value = j.total || repairTotal.value
      needRepair.value = j.need_repair || needRepair.value
      pollRepairJob()
    } catch (e) {
      repairRunning.value = false
      repairDone.value = true
      repairResultVisible.value = true
      repairResultOk.value = false
      repairResultText.value = '修复失败: ' + String((e && e.message) || e)
      setStatus('修复失败: ' + String((e && e.message) || e))
      appAlert('修复失败: ' + String((e && e.message) || e))
    }
  }

  // btApplyJobDone 照抄 js:6416
  function applyJobDone(st, reloadAfter) {
    const target = st.target || 0
    const processed = st.processed || 0
    setRunningUI(false)
    if (st.canceled) {
      setProgress(processed, target, '已停止：共处理 ' + processed + ' 首，成功 ' + ((st.ok || 0) - (st.noop || 0)) + ' 首')
      checkInfoText.value = '刮削元数据已停止'
      setStatus('刮削元数据已停止')
    } else if (st.error && !processed) {
      jobFailed(st.error)
      return
    } else {
      syncRepairFromStatus(st)
      repairDone.value = false
      repairResultVisible.value = false
      let doneMsg = '刮削元数据完成：共处理 ' + processed + ' 首，成功 ' + ((st.ok || 0) - (st.noop || 0)) + ' 首，无变化 ' + (st.noop || 0) + ' 首，失败/跳过 ' + (st.errors || 0) + ' 首'
      if ((st.need_repair || 0) > 0) doneMsg += '，需修复 ' + st.need_repair + ' 首'
      setProgress(processed, target, doneMsg)
      checkInfoText.value = doneMsg
      setStatus(doneMsg)
    }
    if (st.canceled) syncRepairFromStatus(st)
    if (reloadAfter) {
      refreshCheck()
      const songsStore = useSongsStore()
      songsStore.reload()
    }
  }

  // pollScrapeJob 照抄 js:6441：status 轮询；running||!done → 进度；done → applyJobDone。
  // usePoll 语义映射：fetchFn 恒 done:false（完成判定在 onResult 内手动 poll.stop）；
  // onDone 仅在重试耗尽时触发（照抄 scrapePollRetries>10 → btFailed）。
  function pollJob() {
    poll.start(
      () => api('/api/scrapeJob/status').then((r) => json(r)).then((st) => ({ done: false, data: st })),
      {
        onResult: (res) => {
          const st = res.data || {}
          if (st.running || !st.done) {
            setRunningUI(true)
            checkInfoCls.value = 'muted'
            checkInfoText.value = '后台刮削元数据任务正在运行...'
            setProgress(st.processed || 0, st.target || 0, '正在刮削：' + (st.processed || 0) + ' / ' + (st.target || 0))
            return
          }
          applyJobDone(st, true)
          poll.stop()
        },
        onDone: () => {
          // 重试耗尽（照抄 scrapePollRetries>10 → btFailed）
          jobFailed('状态轮询失败')
        },
      }
    )
  }

  // checkExistingScrapeJob 照抄 js:6468：打开时恢复已有任务显示
  async function checkExistingJob() {
    try {
      const st = await api('/api/scrapeJob/status').then((r) => json(r))
      if (!open.value) return
      syncRepairFromStatus(st)
      if (st && st.running) {
        setRunningUI(true)
        checkInfoCls.value = 'muted'
        checkInfoText.value = '检测到未完成的刮削元数据任务，已恢复进度显示'
        setProgress(st.processed || 0, st.target || 0, '正在刮削：' + (st.processed || 0) + ' / ' + (st.target || 0))
        pollJob()
        return
      }
      if (st && st.done && st.started_at && ((st.processed || 0) > 0 || st.canceled)) {
        setRunningUI(false)
        setProgress(st.processed || 0, st.target || 0, '')
        let msg = st.canceled
          ? '上次刮削元数据已停止：共处理 ' + (st.processed || 0) + ' 首，成功 ' + ((st.ok || 0) - (st.noop || 0)) + ' 首'
          : '上次刮削元数据完成：共处理 ' + (st.processed || 0) + ' 首，成功 ' + ((st.ok || 0) - (st.noop || 0)) + ' 首，无变化 ' + (st.noop || 0) + ' 首，失败/跳过 ' + (st.errors || 0) + ' 首'
        if ((st.need_repair || 0) > 0) msg += '，需修复 ' + st.need_repair + ' 首'
        setProgress(st.processed || 0, st.target || 0, msg)
        checkInfoText.value = msg
      } else {
        setRunningUI(false)
      }
      if (st && st.repair_running) {
        repairRunning.value = true
        repairDone.value = false
        repairResultVisible.value = false
        pollRepairJob()
      } else if (st && st.repair_done && (st.repair_total || 0) > 0) {
        applyRepairDone(st)
      }
    } catch (e) { /* 照抄 .catch(function(){}) */ }
  }

  // startIncrementalTagging 照抄 js:6492
  async function start() {
    const fields = selectedFields.value
    if (!fields.length) { appAlert('请至少选择一个要补充的标签'); return }
    resetRepairState()
    resultVisible.value = false
    resultText.value = ''
    resultOk.value = true
    progressVisible.value = false
    stopBtnHidden.value = true
    checkInfoCls.value = 'muted'
    checkInfoText.value = '正在启动刮削元数据任务...'
    setStatus('刮削元数据：启动中...')

    const params = [
      'fields=' + encodeURIComponent(fields.join(',')),
      'scope=' + encodeURIComponent(scope.value),
      'limit=' + encodeURIComponent(String(limit.value)),
      'overwrite=' + (overwrite.value ? '1' : '0'),
      'skip_complete=' + (skipComplete.value ? '1' : '0'),
    ]
    if (scope.value === 'filtered') appendCurrentListFilterParams(params)

    startDisabled.value = true // 照抄 btn.disabled=true（请求期间禁用开始按钮）
    try {
      const j = await api('/api/scrapeJob/start?' + params.join('&')).then((r) => json(r))
      if (!j.started || j.done) {
        checkInfoText.value = '所选标签没有缺失的歌曲'
        resultVisible.value = true
        resultText.value = '所选标签没有缺失的歌曲'
        resultOk.value = true
        setRunningUI(false)
        setStatus('无需补充：所选标签没有缺失')
        return
      }
      // 照抄启动后 info 文案三分支
      if (!overwrite.value && !skipComplete.value) {
        checkInfoText.value = '共找到 ' + (j.total_missing || 0) + ' 首缺少所选标签的歌曲，本次处理 ' + (j.target || 0) + ' 首' + (limit.value === 0 ? '（全部）' : '')
      } else if (!skipComplete.value) {
        checkInfoText.value = '范围内共 ' + (j.total_songs || j.eligible_count || 0) + ' 首歌曲，本次处理 ' + (j.target || 0) + ' 首' + (limit.value === 0 ? '（全部）' : '')
      } else {
        checkInfoText.value = '共找到 ' + (j.total_missing || 0) + ' 首缺少所选标签的歌曲，本次处理 ' + (j.target || 0) + ' 首' + (limit.value === 0 ? '（全部）' : '')
      }
      starting.value = false
      setRunningUI(true)
      setProgress(0, j.target || 0, '准备开始...')
      poll.stop()
      pollJob()
    } catch (e) {
      starting.value = false
      jobFailed(String((e && e.message) || e))
    } finally {
      starting.value = false
    }
  }

  // stopIncrementalTagging 照抄 js:6370：停止按钮 disabled+「正在停止...」+进度文案「正在停止任务...」
  async function stop() {
    stopping.value = true
    progressText.value = '正在停止任务...'
    try {
      const j = await api('/api/scrapeJob/cancel').then((r) => json(r))
      if (!j.cancelling) {
        // 照抄：未进入 cancelling → 隐藏停止按钮（任务已结束）
        stopBtnHidden.value = true
        stopping.value = false
      }
    } catch (e) {
      stopBtnHidden.value = false
      stopping.value = false
      progressText.value = '停止失败: ' + String((e && e.message) || e)
    }
  }

  function openModal() {
    open.value = true
    resetRepairState()
    selectedFields.value = btFieldDefs.map((d) => d[0])
    scope.value = 'filtered'
    limit.value = 0
    overwrite.value = true
    skipComplete.value = true
    checkInfoCls.value = 'muted'
    checkInfoText.value = '正在检查缺失的歌曲...'
    refreshCheck()
    checkExistingJob()
  }

  function closeModal() {
    open.value = false
    // 照抄：modal 关闭后任务在后台继续（pollScrapeJob 的 btResult 存在性检查语义）
    poll.stop()
    repairPoll.stop()
  }

  return {
    open, selectedFields, scope, limit, overwrite, skipComplete,
    checkInfoCls, checkInfoText,
    jobActive, stopBtnHidden, stopping, startDisabled, starting, progressVisible, progressPct, progressText,
    resultVisible, resultText, resultOk,
    needRepair, repairVisible, repairDisabled, repairInfoText, repairBtnText,
    repairRunning, repairDone, repairTotal, repairProcessed, repairOK, repairErrors,
    repairCurrent, repairLastError, repairResultVisible, repairResultText, repairResultOk,
    openModal, closeModal, refreshCheck, start, stop, pollJob, checkExistingJob, repairAll,
    renderBatchTagFilterInfo, currentListFilterSummary,
  }
})