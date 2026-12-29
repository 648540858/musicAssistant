// 回收站 store（原 web.go js() openTrashModal/trashFetch/renderTrashShell/renderTrashList
// 7686-7880 + 删除域 deleteSong/deleteBatch 4426-4444、7028-7052、7282-7300、7398-7410 移植）。
// GET /api/trash?page&size&q → {entries,page,size,matched_total,total_files,total_bytes,total_pages}（mtime 降序）；
// 恢复 POST /api/trash/restore {paths:[]}；全部恢复 POST /api/trash/restoreAll；清空 POST /api/trash/empty（均 appConfirm）。
// 删除联动：单首 POST /api/delete?path=；批量 POST /api/deleteBatch {paths:[]} + usePoll 轮询
// GET /api/deleteBatch/progress；完成后从 songs 列表移除（applyDeletedPaths js:7360 等价）。
import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json } from '../api/client.js'
import { showToast, setStatus } from '../composables/useToast.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { usePoll } from '../composables/usePoll.js'
import { useSongsStore } from './songs.js'

const TRASH_SIZE = 50
const TRASH_AUDIO_EXTS = ['mp3', 'flac', 'm4a', 'ogg', 'wav', 'dsf', 'dff', 'ape', 'wma', 'aiff']

// trashAudioExts（js:7690）：可播放的音频扩展名
export function trashCanPlay(path) {
  const ext = String(path || '').split('.').pop().toLowerCase()
  return TRASH_AUDIO_EXTS.indexOf(ext) >= 0
}

export const useTrashStore = defineStore('trash', () => {
  const query = ref('') // trashQuery
  const lastData = ref(null) // trashLastData
  const page = ref(1) // trashPage
  const size = ref(TRASH_SIZE) // trashSize
  const open = ref(false) // 回收站弹窗显示
  const selected = ref([]) // 批量勾选的回收站条目路径（任务要求的新增交互）
  const loading = ref(false)
  const loadError = ref('')
  const actionBusy = ref('') // 'restore' | 'restoreAll' | 'empty'
  const restoreBusyPath = ref('') // 单条恢复中的路径（按钮 loading）

  // 批删进度条状态（原 dupDeleteProgress js:7028 的 fill/pct/info 语义；由调用方渲染）
  const delProgress = ref({ visible: false, pct: 0, info: '正在移入回收站...' })
  const delPoll = usePoll({ interval: 250, maxRetries: 100 })

  const entries = computed(() => (lastData.value && lastData.value.entries) || [])
  const currentPage = computed(() => Number((lastData.value || {}).page || 1))
  const totalPages = computed(() => Number((lastData.value || {}).total_pages || 0))

  // trashFetch（js:7700）：page/q 可选覆盖；GET /api/trash 存 lastData
  async function trashFetch(pageOverride, qOverride) {
    if (loading.value) return
    if (pageOverride != null) page.value = Number(pageOverride) || 1
    if (qOverride != null) query.value = String(qOverride)
    let u = '/api/trash?page=' + page.value + '&size=' + size.value
    const q = String(query.value || '').trim()
    if (q) u += '&q=' + encodeURIComponent(q)
    loading.value = true
    try {
      const j = await json(await api(u))
      lastData.value = j || {}
      loadError.value = ''
    } catch (e) {
      loadError.value = String((e && e.message) || e)
      lastData.value = null
    } finally {
      loading.value = false
    }
  }

  // openTrashModal（js:7692）：重置 query/page 后打开并加载
  function openModal() {
    query.value = ''
    lastData.value = null
    page.value = 1
    selected.value = []
    open.value = true
    trashFetch()
  }
  function closeModal() {
    open.value = false
  }

  // applyDeletedPaths（js:7360）等价：从 songs store 列表/visiblePaths 移除，
  // 更新 loadedCount/totalCount，选中歌曲若被删则清除（不重拉列表，照抄原语义）。
  function removeSongsFromList(paths) {
    const del = new Set(paths.filter(Boolean))
    const songsStore = useSongsStore()
    let removed = 0
    songsStore.songs = songsStore.songs.filter((s) => {
      if (del.has(s.path)) { removed++; return false }
      return true
    })
    songsStore.visiblePaths = songsStore.visiblePaths.filter((p) => !del.has(p))
    if (del.has(songsStore.selectedPath)) songsStore.selectSong('')
    songsStore.loadedCount = Math.max(0, songsStore.loadedCount - removed)
    songsStore.totalCount = Math.max(songsStore.loadedCount, songsStore.totalCount - removed)
  }

  // 单条恢复（js:7840 区域）/ 批量恢复（任务新增）：同一 API，确认文案照抄单条版
  async function restore(paths) {
    const list = (Array.isArray(paths) ? paths : []).filter(Boolean)
    if (!list.length || actionBusy.value) return
    const ok = await appConfirm(
      list.length === 1 ? '确认恢复这个文件到原位置？' : '确认恢复选中的 ' + list.length + ' 个文件到原位置？',
      { title: '恢复文件', okText: '恢复' }
    )
    if (!ok) return
    actionBusy.value = 'restore'
    restoreBusyPath.value = list.length === 1 ? list[0] : ''
    try {
      const j = await json(await api('/api/trash/restore', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths: list }),
      }))
      const errs = j.errors || []
      if (errs.length) {
        appAlert('恢复失败: ' + ((errs[0] && errs[0].error) || '未知错误'), { title: '恢复结果' })
        return
      }
      showToast('已恢复: ' + ((j.restored && j.restored.length) ? j.restored[0] : list[0]))
      await useSongsStore().reload()
      selected.value = []
      await trashFetch()
    } catch (e) {
      appAlert('恢复失败: ' + ((e && e.message) || e))
    } finally {
      actionBusy.value = ''
      restoreBusyPath.value = ''
    }
  }

  // trashRestoreAll（js:7744）：空回收站提示；确认文案照抄；errors 时 appAlert 首个错误
  async function restoreAll() {
    if (actionBusy.value) return
    const n = Number((lastData.value || {}).total_files || 0)
    if (!n) { appAlert('回收站是空的'); return }
    const ok = await appConfirm('确认将回收站内全部 ' + n + ' 个文件恢复到各自的原位置？\n原路径已被占用的文件会跳过，并在结果中提示。', {
      title: '全部恢复',
      okText: '全部恢复',
    })
    if (!ok) return
    actionBusy.value = 'restoreAll'
    setStatus('正在恢复全部文件...')
    try {
      const j = await json(await api('/api/trash/restoreAll', { method: 'POST' }))
      const restored = j.restored || []
      const errs = j.errors || []
      if (errs.length) {
        appAlert('已恢复 ' + restored.length + ' 个，' + errs.length + ' 个失败。首个错误：' + ((errs[0] && errs[0].error) || '未知错误'), { title: '全部恢复结果' })
      }
      if (restored.length) {
        showToast('已恢复 ' + restored.length + ' 个文件')
        setStatus('已恢复 ' + restored.length + ' 个文件')
        await useSongsStore().reload()
      }
      query.value = ''
      page.value = 1
      selected.value = []
      await trashFetch()
    } catch (e) {
      setStatus('全部恢复失败: ' + ((e && e.message) || e))
      appAlert('全部恢复失败: ' + ((e && e.message) || e))
    } finally {
      actionBusy.value = ''
    }
  }

  // trashEmpty（js:7761）：danger 确认；文案照抄
  async function empty() {
    if (actionBusy.value) return
    const ok = await appConfirm('确认永久删除回收站内所有文件？\n删除后无法恢复。', {
      title: '清空回收站',
      danger: true,
      okText: '清空',
    })
    if (!ok) return
    actionBusy.value = 'empty'
    try {
      const j = await json(await api('/api/trash/empty', { method: 'POST' }))
      showToast('回收站已清空（' + (j.removed || 0) + ' 个文件）')
      setStatus('回收站已清空')
      query.value = ''
      page.value = 1
      selected.value = []
      await trashFetch()
    } catch (e) {
      appAlert('清空回收站失败: ' + ((e && e.message) || e))
    } finally {
      actionBusy.value = ''
    }
  }

  // deleteSong（js:4426 deleteCurrentSong 移植）：单首移入回收站；
  // 勾选「彻底删除」时直接删除文件（permanent=1，不进回收站）。
  // 原实现另有 closeModal/焦点卡片选择/播放器关闭——属卡片/播放器域，由接线方处理。
  async function deleteSong(path, name) {
    const p = String(path || '')
    if (!p) return
    const ok = await appConfirm('确认将“' + (name || p) + '”移入回收站？\n可在操作历史中撤销恢复。', {
      title: '删除文件',
      okText: '移入回收站',
      extraText: '彻底删除',
      extraDanger: true,
    })
    if (!ok) return
    const permanent = appDialogChecked()
    setStatus(permanent ? '正在彻底删除...' : '正在移入回收站...')
    try {
      const j = await json(await api('/api/delete?path=' + encodeURIComponent(p) + (permanent ? '&permanent=1' : ''), { method: 'POST' }))
      if (j.error) throw new Error(j.error)
      removeSongsFromList([p])
      setStatus((permanent ? '已彻底删除: ' : '已移入回收站: ') + p)
    } catch (e) {
      setStatus('删除失败: ' + ((e && e.message) || e))
      appAlert('删除失败: ' + ((e && e.message) || e))
    }
  }

  // deleteBatch（js:7282/7398 + dupDeleteProgressStart 7028 移植）：批量移入回收站 + 进度轮询。
  // 完成后 removeSongsFromList（原 applyDeletedPaths）；errors 时 appAlert 逐条文案照抄。
  async function deleteBatch(paths) {
    const list = (Array.isArray(paths) ? paths : []).filter(Boolean)
    if (!list.length) { appAlert('请先勾选要删除的文件'); return }
    const ok = await appConfirm('确认将选中的 ' + list.length + ' 个文件移入回收站？\n可在操作历史中撤销恢复。', {
      title: '删除文件',
      okText: '移入回收站',
      extraText: '彻底删除',
      extraDanger: true,
    })
    if (!ok) return
    const permanent = appDialogChecked()
    setStatus('正在移入回收站...')
    // 进度轮询（原 dupDeleteProgressStart：running 时更新条；停止由 POST 完成驱动）
    delProgress.value = { visible: true, pct: 0, info: '正在移入回收站...' }
    delPoll.start(
      () => api('/api/deleteBatch/progress').then(json).then((st) => {
        if (st && st.running) {
          const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round(st.processed * 100 / st.total))) : 0
          delProgress.value = {
            visible: true,
            pct,
            info: st.finalizing && !st.done
              ? '文件已移入回收站，正在更新索引与数据库…'
              : '正在移入回收站 ' + st.processed + ' / ' + st.total + (st.errors ? ('，失败 ' + st.errors) : ''),
          }
        }
        return { done: false, data: st }
      }),
      { onDone: () => { delProgress.value.visible = false } }
    )
    try {
      const j = await json(await api('/api/deleteBatch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths: list, permanent }),
      }))
      delPoll.stop()
      delProgress.value.visible = false
      const deleted = j.deleted || []
      const errors = j.errors || []
      if (!deleted.length) {
        const emsg = (errors[0] && (errors[0].error || errors[0].path)) || '未知错误'
        setStatus('删除失败: ' + emsg)
        appAlert('删除失败: ' + emsg)
        return
      }
      removeSongsFromList(deleted)
      const msg = (permanent ? '已彻底删除 ' : '已移入回收站 ') + deleted.length + ' 个文件' + (errors.length ? ('，失败 ' + errors.length + ' 个') : '')
      setStatus(msg)
      if (errors.length) {
        appAlert(msg + '\n' + errors.map((e) => (e.path || '') + ' → ' + (e.error || '')).join('\n'))
      }
    } catch (e) {
      delPoll.stop()
      delProgress.value.visible = false
      setStatus('删除失败: ' + ((e && e.message) || e))
      appAlert('删除失败: ' + ((e && e.message) || e))
    }
  }

  // 彻底删除回收站条目（新增）：文件直接移除，不可恢复；
  // 与 restore 对称，单个失败不影响其余，完成后重新拉取列表。
  async function purge(paths) {
    const list = (Array.isArray(paths) ? paths : []).filter(Boolean)
    if (!list.length || actionBusy.value) return
    const ok = await appConfirm(
      list.length === 1
        ? '确认彻底删除这个文件？\n文件将被直接删除，无法恢复。'
        : '确认彻底删除选中的 ' + list.length + ' 个文件？\n文件将被直接删除，无法恢复。',
      { title: '彻底删除', okText: '彻底删除', danger: true }
    )
    if (!ok) return
    actionBusy.value = 'purge'
    try {
      const j = await json(await api('/api/trash/delete', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paths: list }),
      }))
      const errs = j.errors || []
      const removed = j.removed || []
      if (errs.length) {
        appAlert('部分文件彻底删除失败: ' + ((errs[0] && errs[0].error) || '未知错误'), { title: '删除结果' })
      }
      if (removed.length) {
        showToast('已彻底删除 ' + removed.length + ' 个文件')
        setStatus('已彻底删除 ' + removed.length + ' 个文件')
      }
      await trashFetch()
    } catch (e) {
      appAlert('彻底删除失败: ' + ((e && e.message) || e))
    } finally {
      actionBusy.value = ''
    }
  }

  function toggleSelected(path) {
    const i = selected.value.indexOf(path)
    if (i >= 0) selected.value.splice(i, 1)
    else selected.value.push(path)
  }

  return {
    query, lastData, page, size, open, selected, loading, loadError,
    entries, currentPage, totalPages, delProgress, actionBusy, restoreBusyPath,
    trashFetch, openModal, closeModal, restore, restoreAll, empty, purge,
    deleteSong, deleteBatch, toggleSelected, removeSongsFromList, trashCanPlay,
  }
})