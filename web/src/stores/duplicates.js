// 重复检测 store（原 dup* 状态机 web.go:6853-7400 移植）。
// 状态照抄：dupViewMode/dupSummary/dupDetail/dupDetailPage/dupDetailPageSize(50)/dupDetailLoadedPages/
// dupAutoLoading/dupTrackLegendRendered/dupAlbumLegendRendered/dupDetecting/dupGen；
// dupDeletePollTimer/dupDeletePollSeq → usePoll seq 语义。
// API：/api/duplicates（概览，检测同步执行）、/api/duplicates/progress（轮询）、
// /api/duplicates/detail?page&page_size、/api/duplicates/deleteAll、/api/deleteBatch + /api/deleteBatch/progress。
import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json } from '../api/client.js'
import { usePoll } from '../composables/usePoll.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { showToast, setStatus } from '../composables/useToast.js'
import { useSongsStore } from './songs.js'

const PAGE_SIZE = 50 // 照抄 dupDetailPageSize=50

export const useDuplicatesStore = defineStore('duplicates', () => {
  // ---- 视图状态机（照抄 web.go:6853-6864）----
  const modalOpen = ref(false) // 弹窗可见性（原 openTools 打开 #toolsModal 的语义）
  const viewMode = ref('summary') // summary | detail
  const summary = ref(null) // {priority, summary:{track_groups,...,recommended_delete}, track_total, album_total}
  const detail = ref(null) // {page, page_size, total, track_total, album_total, groups, priority}
  const detailPage = ref(1)
  const detailPageSize = ref(PAGE_SIZE)
  const detailLoadedPages = ref(1)
  const autoLoading = ref(false)
  const trackLegendRendered = ref(false)
  const albumLegendRendered = ref(false)
  const detecting = ref(false)
  const gen = ref(0) // 世代号：旧检测流程作废（照抄 dupGen）

  // ---- 检测进度条（照抄 dupProgressHtml/dupPoll 文案）----
  const detectPct = ref(0)
  const detectInfo = ref('正在扫描曲库并比对…')
  const detectError = ref('') // 照抄：检测失败时内容区显示 warn 框「检测失败: e」
  const detectPoll = usePoll({ interval: 250 })
  let detectSeen = false

  // 删除按钮 busy（照抄 dupSetBtnBusy）
  const deleteAllBusy = ref(false)
  const selectedDeleteBusy = ref(false) // 图例区「移入回收站」按钮 busy（照抄 dupSetBtnBusy(btn,true)）
  const deleteBusyPath = ref('') // 逐首删除时该行按钮显示 spinner「正在移入...」
  const detailBusy = ref(false) // 点击「查看详情」加载中

  // ---- 删除进度条（照抄 dupDeleteBarUpdate 文案）----
  const deleteBarVisible = ref(false)
  const deletePct = ref(0)
  const deleteInfo = ref('正在移入回收站...')
  const deletePoll = usePoll({ interval: 250 })

  const groups = computed(() => (detail.value && detail.value.groups) || [])
  const totalPages = computed(() => {
    const j = detail.value || {}
    const total = j.total || 0
    const pageSize = j.page_size || detailPageSize.value
    return Math.max(1, Math.ceil(total / pageSize))
  })
  const recommendedDelete = computed(() => (summary.value && summary.value.summary && summary.value.summary.recommended_delete) || 0)

  function priorityLabel(p) {
    const labels = { quality: '音质优先', size: '大小优先', metadata: '元数据优先' }
    return labels[p || ''] || '音质优先'
  }

  // dupHasDiff 照抄 web.go:6930
  function dupHasDiff(vals) {
    if (!vals || !vals.length) return false
    const first = String(vals[0] == null ? '' : vals[0]).trim()
    for (let i = 1; i < vals.length; i++) {
      if (String(vals[i] == null ? '' : vals[i]).trim() !== first) return true
    }
    return false
  }

  // dupProtectedPathsFromGroups 照抄 web.go:6951：专辑组 delete 集中的歌曲组 keep 不受保护
  function dupProtectedPathsFromGroups(gs) {
    const prot = {}
    const albumDel = {}
    for (const g of gs) {
      if (g && g.kind === 'album') {
        for (const d of g.delete || []) if (d) albumDel[d] = true
      }
    }
    for (const g of gs) {
      if (g && g.kind === 'track' && g.keep && !albumDel[g.keep]) prot[g.keep] = true
    }
    return prot
  }

  // ---- open（照抄 openTools js:6865）----
  function open() {
    modalOpen.value = true
    gen.value++
    deletePoll.stop()
    deleteBarVisible.value = false
    deleteAllBusy.value = false
    deleteBusyPath.value = ''
    detectError.value = ''
    detecting.value = false // 旧检测已由世代号作废，允许立即开始新检测
    viewMode.value = 'summary'
    summary.value = null
    detail.value = null
    detailPage.value = 1
    detailLoadedPages.value = 1
    trackLegendRendered.value = false
    albumLegendRendered.value = false
    detect()
  }

  function close() {
    modalOpen.value = false
    gen.value++ // 作废在途检测/轮询
    detectPoll.stop()
    deletePoll.stop()
    deleteBarVisible.value = false
  }

  function updateDetectBar(st) {
    if (st.stage === 'fingerprinting') {
      const fpTotal = st.fingerprint_total || 0
      const fpDone = st.fingerprint_done || 0
      detectPct.value = fpTotal > 0 ? Math.max(0, Math.min(100, Math.round((fpDone * 100) / fpTotal))) : 0
      detectInfo.value = '正在采集音频指纹 ' + fpDone + ' / ' + fpTotal +
        (st.fingerprint_cached ? '（缓存命中 ' + st.fingerprint_cached + ' 首）' : '')
      return
    }
    const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round((st.processed * 100) / st.total))) : 0
    detectPct.value = pct
    detectInfo.value = st.total > 0 ? '已比对 ' + st.processed + ' / ' + st.total + ' 首' : '正在扫描曲库...'
  }

  // 异步检测：启动后台任务 + 轮询进度 + 完成后读取结果缓存
  function detect() {
    if (detecting.value) { showToast('正在检测中，请稍候...'); return }
    const myGen = gen.value
    detecting.value = true
    detectError.value = ''
    detectPct.value = 0
    detectInfo.value = '正在扫描曲库并比对…'
    detectSeen = false

    // 检测在后台异步执行：先启动任务，再轮询进度，完成后读取结果缓存，
    // 避免长时间 HTTP 请求被网关 504。
    const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
    ;(async () => {
      try {
        await api('/api/duplicates?async=1').then((r) => json(r))
        let result = null
        while (myGen === gen.value) {
          const st = await api('/api/duplicates/progress').then((r) => r.json())
          if (myGen !== gen.value) return
          if (st) {
            if (st.stage || st.running) detectSeen = true
            updateDetectBar(st)
          }
          if (!st || (!st.running && st.stage === 'done')) break
          await sleep(300)
        }
        if (myGen !== gen.value) return
        result = await api('/api/duplicates/result').then((r) => json(r))
        detectPoll.stop()
        detecting.value = false
        if (myGen !== gen.value) return
        if (!result || result.ok === false) {
          detectError.value = String((result && result.error) || '重复检测结果为空，请重新检测')
          return
        }
        summary.value = result
        detail.value = null
        viewMode.value = 'summary'
        detailPage.value = 1
        trackLegendRendered.value = false
        albumLegendRendered.value = false
      } catch (e) {
        detectPoll.stop()
        detecting.value = false
        if (myGen !== gen.value) return
        detectError.value = String((e && e.message) || e)
      }
    })()
  }

  // dupRefresh 照抄 js:6897
  function refresh() {
    if (detecting.value) { showToast('正在检测中，请稍候...'); return }
    detect()
  }

  // dupLoadDetailPage 照抄 js:6993：400 缓存空 → appAlert(j.error) 回概览（照抄）
  async function loadDetailPage() {
    if (detailBusy.value) return
    detailBusy.value = true
    viewMode.value = 'detail'
    detailPage.value = 1
    try {
      const j = await api('/api/duplicates/detail?page=' + detailPage.value + '&page_size=' + detailPageSize.value).then((r) => json(r))
      if (j.error) {
        appAlert(j.error)
        viewMode.value = 'summary'
        return
      }
      detail.value = j
      detailLoadedPages.value = j.page || 1
      trackLegendRendered.value = false
      albumLegendRendered.value = false
    } catch (e) {
      // json() 对 400 抛 Error(j.error)（含「重复检测结果缓存为空，请先运行检测（刷新）」）
      appAlert('加载明细失败: ' + String((e && e.message) || e))
      viewMode.value = 'summary'
    } finally {
      detailBusy.value = false
    }
  }

  // dupLoadMoreDetail 照抄 js:7201：autoLoading 锁 + 追加下一页；失败回退 page--
  async function loadMoreDetail() {
    if (!detail.value || autoLoading.value) return
    if (detailLoadedPages.value >= totalPages.value) return
    autoLoading.value = true
    detailPage.value++
    try {
      const j = await api('/api/duplicates/detail?page=' + detailPage.value + '&page_size=' + detailPageSize.value).then((r) => json(r))
      if (j.error) {
        appAlert(j.error)
        detailPage.value--
        autoLoading.value = false
        return
      }
      detail.value = j
      detailLoadedPages.value = j.page || detailLoadedPages.value + 1
    } catch (e) {
      detailPage.value--
      autoLoading.value = false
      appAlert('加载下一页失败')
    } finally {
      autoLoading.value = false
    }
  }

  function backToSummary() {
    viewMode.value = 'summary'
  }

  // ---- 删除进度轮询（照抄 dupDeleteProgressStart/Stop js:7028/7052，seq 语义→usePoll）----
  function updateDeleteBar(st) {
    const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round((st.processed * 100) / st.total))) : 0
    deletePct.value = pct
    if (st.finalizing && !st.done) deleteInfo.value = '文件已移入回收站，正在更新索引与数据库…'
    else deleteInfo.value = '正在移入回收站 ' + st.processed + ' / ' + st.total + (st.errors ? '，失败 ' + st.errors : '')
  }

  function deleteProgressStart() {
    deletePoll.stop()
    deleteBarVisible.value = true
    deletePct.value = 0
    deleteInfo.value = '正在移入回收站...'
    deletePoll.start(
      () => api('/api/deleteBatch/progress').then((r) => r.json()).then((st) => ({ done: false, data: st })),
      { onResult: (res) => { if (res.data && res.data.running) updateDeleteBar(res.data) } }
    )
  }

  function deleteProgressStop() {
    deletePoll.stop()
    deleteBarVisible.value = false
  }

  // applyDeletedPaths 的 Vue 版：删除后刷新曲库列表（songs.js 契约：重复删除后刷新列表）
  async function refreshSongs() {
    const songsStore = useSongsStore()
    await songsStore.reload()
  }

  function deleteErrorsAlert(j2, permanent = false) {
    const deleted = j2.deleted || []
    const errors = j2.errors || []
    const msg = (permanent ? '已彻底删除 ' : '已移入回收站 ') + deleted.length + ' 个重复文件' + (errors.length ? '，失败 ' + errors.length + ' 个' : '')
    if (errors.length) {
      appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
    }
    return { msg, deleted, errors }
  }

  // dupDeleteAllFromSummary 照抄 js:7058：推荐项批量删除 + 轮询 + 概览刷新 + 列表刷新
  async function deleteAllFromSummary() {
    const rec = recommendedDelete.value
    if (!rec) { appAlert('没有可批量移入回收站的重复文件'); return }
    const prio = priorityLabel(summary.value && summary.value.priority)
    const ok = await appConfirm('确认将全部 ' + rec + ' 个按「' + prio + '」策略建议删除的重复文件移入回收站？\n可在操作历史中撤销恢复。', { title: '删除重复文件', okText: '移入回收站', danger: true, extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    deleteAllBusy.value = true // 照抄 dupSetBtnBusy(btn,true)
    deleteProgressStart()
    setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
    try {
      const j2 = await api('/api/duplicates/deleteAll' + (permanent ? '?permanent=1' : ''), { method: 'POST' }).then((r) => json(r))
      deleteProgressStop()
      deleteAllBusy.value = false
      const { msg, deleted, errors } = deleteErrorsAlert(j2, permanent)
      if (!deleted.length) {
        setStatus(errors.length ? '删除失败: ' + msg : '没有文件被删除')
        if (errors.length) appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
        return
      }
      await refreshSongs()
      detail.value = null
      viewMode.value = 'summary'
      detailPage.value = 1
      if (j2.summary) summary.value = j2
      setStatus(msg)
      showToast(msg)
      if (errors.length) appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
    } catch (e) {
      deleteProgressStop()
      deleteAllBusy.value = false
      setStatus('删除失败: ' + String((e && e.message) || e))
      appAlert('删除失败: ' + String((e && e.message) || e))
    }
  }

  // 通用批量删除（deleteBatch {paths:[], permanent} + 轮询）
  async function deletePaths(paths, opts = {}) {
    if (!paths.length) return
    const permanent = !!opts.permanent
    deleteProgressStart()
    setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
    try {
      const j = await api('/api/deleteBatch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths, permanent }),
      }).then((r) => json(r))
      deleteProgressStop()
      const deleted = j.deleted || []
      const errors = j.errors || []
      if (!deleted.length) {
        const emsg = (errors[0] && (errors[0].error || errors[0].path)) || '未知错误'
        setStatus('删除失败: ' + emsg)
        appAlert('删除失败: ' + emsg)
        if (opts.onFail) opts.onFail()
        return
      }
      await refreshSongs()
      const msg = (permanent ? '已彻底删除 ' : '已移入回收站 ') + deleted.length + ' 个重复文件' + (errors.length ? '，失败 ' + errors.length + ' 个' : '')
      setStatus(msg)
      if (opts.onDone) opts.onDone(deleted, errors)
      if (errors.length) appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
    } catch (e) {
      deleteProgressStop()
      setStatus('删除失败: ' + String((e && e.message) || e))
      appAlert('删除失败: ' + String((e && e.message) || e))
      if (opts.onFail) opts.onFail()
    }
  }

  // dupDeleteOne 照抄 js:7274：逐首删除；成功后 dupReloadDetailPage（detail 模式→重载明细页）
  async function deleteOne(path) {
    if (!path) return
    const ok = await appConfirm('确认将 ' + path + ' 移入回收站？\n可在操作历史中撤销恢复。', { title: '删除重复文件', okText: '移入回收站', danger: true, extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    deleteBusyPath.value = path
    await deletePaths([path], {
      permanent,
      onDone: () => {
        deleteBusyPath.value = ''
        if (viewMode.value === 'detail') loadDetailPage() // 照抄 dupReloadDetailPage
      },
      onFail: () => { deleteBusyPath.value = '' },
    })
    deleteBusyPath.value = ''
  }

  // deleteSelectedDuplicates 的实现体（勾选 paths 由组件收集，排除保护项）
  async function deleteSelectedPaths(checkedPaths) {
    const prot = dupProtectedPathsFromGroups(groups.value)
    const paths = []
    const seen = {}
    for (const v of checkedPaths) {
      if (v && !prot[v] && !seen[v]) { seen[v] = true; paths.push(v) }
    }
    if (!paths.length) {
      appAlert('请先勾选要移入回收站的重复曲目（「建议保留」项不会被批量删除）')
      return
    }
    const ok = await appConfirm('确认将选中的 ' + paths.length + ' 个重复文件移入回收站？\n可在操作历史中撤销恢复。', { title: '删除重复文件', okText: '移入回收站', extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    selectedDeleteBusy.value = true
    await deletePaths(paths, { permanent })
    selectedDeleteBusy.value = false
  }

  return {
    viewMode, summary, detail, detailPage, detailPageSize, detailLoadedPages,
    autoLoading, trackLegendRendered, albumLegendRendered, detecting, gen,
    groups, totalPages, recommendedDelete,
    detectPct, detectInfo, detectError, deleteBarVisible, deletePct, deleteInfo,
    deleteAllBusy, selectedDeleteBusy, deleteBusyPath, detailBusy,
    modalOpen, open, close, detect, refresh, loadDetailPage, loadMoreDetail, backToSummary,
    deleteAllFromSummary, deleteSelectedPaths, deleteOne, deletePaths,
    dupHasDiff, dupProtectedPathsFromGroups, priorityLabel, refreshSongs,
  }
})
