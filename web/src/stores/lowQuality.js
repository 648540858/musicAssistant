// 低质音频清理 store：扫描全库 -> 汇总/分页明细（按分类筛选）-> 勾选批量或逐首移入回收站（可撤销）。
import { defineStore } from 'pinia'
import { ref, computed, watch } from 'vue'
import { api, json } from '../api/client.js'
import { usePoll } from '../composables/usePoll.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { showToast, setStatus } from '../composables/useToast.js'
import { useSongsStore } from './songs.js'
import { useSettingsStore } from './settings.js'

export const useLowQualityStore = defineStore('lowQuality', () => {
  const modalOpen = ref(false)
  const scanning = ref(false)
  const scanError = ref('')
  const scanSeq = ref(0)
  const summary = ref(null) // {total_songs, total_bytes, counts}
  const total = ref(0)
  const scannedAt = ref(0)
  const items = ref([])
  const page = ref(1)
  const pageSize = ref(50)
  const pages = ref(1)
  const reason = ref('')
  const detailLoading = ref(false)

  const selectedPaths = ref([])
  const busyPath = ref('')
  const deleteBusy = ref(false)
  const deleteBarVisible = ref(false)
  const deletePct = ref(0)
  const deleteInfo = ref('正在移入回收站...')
  const deletePoll = usePoll({ interval: 250 })

  const settingsStore = useSettingsStore()
  const filters = computed(() => settingsStore.lowQualityFilters || [])
  const options = computed(() => settingsStore.lowQualityOptions || [])
  const enabledOptions = computed(() => {
    const set = new Set(filters.value)
    return options.value.filter((o) => set.has(o.code))
  })
  const filterCounts = computed(() => {
    const counts = (summary.value && summary.value.counts) || {}
    return enabledOptions.value.map((o) => ({
      code: o.code,
      label: o.label,
      count: Number(counts[o.code] || 0),
    }))
  })
  const selectedCount = computed(() => selectedPaths.value.length)
  const totalPages = computed(() => Math.max(1, pages.value || 1))
  const noFilters = computed(() => !filters.value.length)
  const allPageSelected = computed(() => {
    if (!items.value.length) return false
    const set = new Set(selectedPaths.value)
    return items.value.every((it) => set.has(it.path))
  })

  function open() {
    modalOpen.value = true
    selectedPaths.value = []
    reason.value = ''
    page.value = 1
    summary.value = null
    total.value = 0
    scannedAt.value = 0
    items.value = []
    scanError.value = ''
    deletePoll.stop()
    deleteBarVisible.value = false
    startScan()
  }

  function close() {
    modalOpen.value = false
    deletePoll.stop()
    deleteBarVisible.value = false
  }

  async function ensureSettings() {
    if (!settingsStore.settings) {
      await settingsStore.ensureLoaded()
    }
  }

  async function startScan() {
    const seq = ++scanSeq.value
    scanning.value = true
    scanError.value = ''
    deleteBarVisible.value = false
    try {
      await ensureSettings()
      if (seq !== scanSeq.value) return
      const j = await api('/api/lowquality').then((r) => json(r))
      if (seq !== scanSeq.value) return
      summary.value = j.summary || { total_songs: 0, total_bytes: 0, counts: {} }
      total.value = Number(j.total || 0)
      scannedAt.value = Number(j.scanned_at || 0)
      if (Array.isArray(j.filters) && Array.isArray(settingsStore.lowQualityFilters) &&
          j.filters.join(',') !== settingsStore.lowQualityFilters.join(',')) {
        settingsStore.lowQualityFilters = j.filters.slice()
      }
      selectedPaths.value = []
      if (noFilters.value) {
        items.value = []
        page.value = 1
        pages.value = 1
        scanning.value = false
        return
      }
      if (reason.value && !filters.value.includes(reason.value)) reason.value = ''
      await loadPage(1, seq)
    } catch (e) {
      if (seq !== scanSeq.value) return
      scanError.value = String((e && e.message) || e)
    } finally {
      if (seq === scanSeq.value) scanning.value = false
    }
  }

  async function loadPage(p, seq = scanSeq.value) {
    if (noFilters.value) {
      items.value = []
      total.value = 0
      pages.value = 1
      page.value = 1
      return
    }
    detailLoading.value = true
    try {
      const qs = new URLSearchParams()
      qs.set('page', String(p || 1))
      qs.set('page_size', String(pageSize.value))
      if (reason.value) qs.set('reason', reason.value)
      const j = await api('/api/lowquality/detail?' + qs.toString()).then((r) => json(r))
      if (seq !== scanSeq.value) return
      items.value = j.items || []
      page.value = Number(j.page || p || 1)
      pages.value = Number(j.pages || 1)
      total.value = Number(j.total || 0)
      // 保留跨页勾选；重新扫描时清空选择避免残留已删除项
    } catch (e) {
      if (seq !== scanSeq.value) return
      scanError.value = String((e && e.message) || e)
    } finally {
      if (seq === scanSeq.value) detailLoading.value = false
    }
  }

  async function setReason(r) {
    reason.value = r || ''
    page.value = 1
    await loadPage(1)
  }

  async function goPage(p) {
    const n = Math.max(1, Math.min(totalPages.value, Number(p) || 1))
    if (n === page.value && items.value.length) return
    await loadPage(n)
  }

  function isSelected(path) {
    return selectedPaths.value.includes(path)
  }

  function toggleSelect(path) {
    if (!path) return
    const i = selectedPaths.value.indexOf(path)
    if (i >= 0) selectedPaths.value.splice(i, 1)
    else selectedPaths.value.push(path)
  }

  function togglePageAll() {
    const all = items.value.map((it) => it.path).filter(Boolean)
    if (!all.length) return
    const set = new Set(selectedPaths.value)
    if (all.every((p) => set.has(p))) {
      for (const p of all) set.delete(p)
    } else {
      for (const p of all) set.add(p)
    }
    selectedPaths.value = Array.from(set)
  }

  function clearSelection() {
    selectedPaths.value = []
  }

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

  async function refreshSongs() {
    const songsStore = useSongsStore()
    await songsStore.reload()
  }

  async function deletePaths(paths, permanent = false) {
    if (!paths.length) return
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
        return false
      }
      await refreshSongs()
      const msg = (permanent ? '已彻底删除 ' : '已移入回收站 ') + deleted.length + ' 个低质音频文件' + (errors.length ? '，失败 ' + errors.length + ' 个' : '')
      setStatus(msg)
      showToast(msg)
      if (errors.length) appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
      return true
    } catch (e) {
      deleteProgressStop()
      const msg = String((e && e.message) || e)
      setStatus('删除失败: ' + msg)
      appAlert('删除失败: ' + msg)
      return false
    }
  }

  async function deleteSelected() {
    const paths = selectedPaths.value.slice()
    if (!paths.length) {
      appAlert('请先勾选要移入回收站的低质音频文件')
      return
    }
    const ok = await appConfirm('确认将选中的 ' + paths.length + ' 个低质音频文件移入回收站？\n可在操作历史中撤销恢复。', { title: '低质清理', okText: '移入回收站', danger: true, extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    deleteBusy.value = true
    const done = await deletePaths(paths, permanent)
    deleteBusy.value = false
    if (done) {
      selectedPaths.value = []
      await startScan()
    }
  }

  async function deleteOne(path) {
    if (!path) return
    const ok = await appConfirm('确认将 ' + path + ' 移入回收站？\n可在操作历史中撤销恢复。', { title: '低质清理', okText: '移入回收站', danger: true, extraText: '彻底删除', extraDanger: true })
    if (!ok) return
    const permanent = appDialogChecked()
    busyPath.value = path
    const done = await deletePaths([path], permanent)
    busyPath.value = ''
    if (done) {
      selectedPaths.value = selectedPaths.value.filter((p) => p !== path)
      await startScan()
    }
  }

  // 设置中的识别分类变化后（保存成功），若弹窗打开且有结果则自动重新扫描
  let filterSaveTimer = null
  watch(filters, () => {
    if (!modalOpen.value || scanning.value) return
    if (filterSaveTimer) clearTimeout(filterSaveTimer)
    filterSaveTimer = setTimeout(() => {
      filterSaveTimer = null
      if (modalOpen.value && !scanning.value) startScan()
    }, 700)
  }, { deep: true })

  return {
    modalOpen, scanning, scanError, summary, total, scannedAt, items, page, pageSize, pages,
    reason, detailLoading, selectedPaths, selectedCount, busyPath, deleteBusy,
    deleteBarVisible, deletePct, deleteInfo, filters, options, enabledOptions, filterCounts,
    totalPages, noFilters, allPageSelected,
    open, close, startScan, loadPage, setReason, goPage,
    isSelected, toggleSelect, togglePageAll, clearSelection,
    deleteSelected, deleteOne, deletePaths,
  }
})
