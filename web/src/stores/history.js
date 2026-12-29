// 操作历史 store（原 web.go js() openHistory/loadHistory/renderHistory/undoOp/historyClear
// 7468-7684 移植）。
// GET /api/history?limit=50&offset= → {operations,total,has_more}；
// 撤销 POST /api/undo?id=&continue_error=（400 已撤销 / 409 进行中，服务端文案经 json() 抛出）
// + usePoll 轮询 GET /api/undo/progress；清空 POST /api/history/clear（appConfirm 后）。
import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { api, json } from '../api/client.js'
import { showToast, setStatus } from '../composables/useToast.js'
import { appConfirm, appAlert, appDialogChecked } from '../composables/useDialog.js'
import { usePoll } from '../composables/usePoll.js'
import { useSongsStore } from './songs.js'

const HISTORY_LIMIT = 50

// histTypeInfo（js:7473）：操作类型 → {label,icon,cls}；cls 用于 hist-card 的 kind-* 左边框色。
export function histTypeInfo(type) {
  if (type === 'metadata') return { label: '元数据补全', icon: 'ri-magic-line', cls: 'scrape' }
  if (type === 'scrape') return { label: '刮削补充', icon: 'ri-magic-line', cls: 'scrape' }
  if (type === 'edit') return { label: '手动编辑', icon: 'ri-edit-line', cls: 'edit' }
  if (type === 'repair') return { label: '修复文件', icon: 'ri-magic-line', cls: 'metadata' }
  if (type === 'organize') return { label: '整理归档', icon: 'ri-folder-settings-line', cls: 'organize' }
  if (type === 'delete') return { label: '移入回收站', icon: 'ri-delete-bin-line', cls: 'delete' }
  return { label: type || '操作', icon: 'ri-history-line', cls: 'other' }
}

// deleteOpUndoable（js:7481）：新版删除记录带回收站路径（trash_path / moves）可撤销；
// 旧版永久删除记录无这些信息，不可恢复。
export function deleteOpUndoable(o) {
  const d = (o && o.details) || {}
  return !!(d.trash_path || (Array.isArray(d.moves) && d.moves.length > 0))
}

// historyMatches（js:7541）：filter（all/undoable/undone/delete）+ query 搜索，照抄 haystack 构造。
export function historyMatches(o, filter, query) {
  if (filter === 'undoable' && (o.undone || (o.type === 'delete' && !deleteOpUndoable(o)))) return false
  if (filter === 'undone' && !o.undone) return false
  if (filter === 'delete' && o.type !== 'delete') return false
  const q = String(query || '').trim().toLowerCase()
  if (!q) return true
  const info = histTypeInfo(o.type)
  const hay = [String(o.id || ''), o.type || '', info.label, ...(o.type === 'delete' && o.details && o.details.permanent ? ['彻底删除'] : []), o.path || '', o.new_path || '', o.source || '', new Date((o.time || 0) * 1000).toLocaleString()].join(' ').toLowerCase()
  return hay.indexOf(q) >= 0
}

export const useHistoryStore = defineStore('history', () => {
  const ops = ref([]) // historyOps
  const filter = ref('all') // historyFilter
  const query = ref('') // historyQuery
  const total = ref(0) // historyTotal
  const hasMore = ref(false) // historyHasMore
  const open = ref(false) // #historyModal 显示
  const loading = ref(false)
  const loadError = ref('')
  const clearing = ref(false)
  const undoingId = ref(null)

  // 撤销进度条（histUndoProgress/histProgFill/histProgPct/histProgInfo）
  const undoProgress = ref({ visible: false, pct: 0, info: '准备中...' })
  let undoSeen = false

  // 撤销进度轮询：原 250ms 间隔、失败 600ms 延迟且无限重试（usePoll 统一为 interval*2 重试）
  const undoPoll = usePoll({ interval: 250, maxRetries: 100 })

  // undoUpdateBar（js:7647）：进度条宽度/百分比/信息文案照抄
  function undoBarUpdate(st) {
    const pct = st.total > 0 ? Math.max(0, Math.min(100, Math.round(st.processed * 100 / st.total))) : 0
    undoProgress.value = {
      visible: true,
      pct,
      info: st.finalizing && !st.done
        ? '文件已移回原位，正在更新索引与数据库…'
        : '已处理 ' + st.processed + ' / ' + st.total + (st.errors ? ('，失败 ' + st.errors) : ''),
    }
  }

  // loadHistory(reset)：照抄 js:7526——reset 时 offset=0 并替换列表，否则 offset=ops.length 追加；
  // hasMore = !!j.has_more && ops.length < historyTotal。
  async function loadHistory(reset) {
    if (reset !== false) reset = true
    const off = reset ? 0 : ops.value.length
    loading.value = true
    try {
      const j = await json(await api('/api/history?limit=' + HISTORY_LIMIT + '&offset=' + off))
      const list = j.operations || []
      const t = Number(j.total || 0)
      if (t) total.value = t
      if (reset) ops.value = list
      else ops.value = ops.value.concat(list)
      hasMore.value = !!j.has_more && ops.value.length < total.value
      loadError.value = ''
    } catch (e) {
      loadError.value = String((e && e.message) || e)
    } finally {
      loading.value = false
    }
  }

  // openHistory（js:7487）：打开弹窗并加载
  function openModal() {
    open.value = true
    loadHistory(true)
  }
  function closeModal() {
    open.value = false
  }

  // 筛选 tab 计数（renderHistory js:7560 的 undoable/undone/deletes 统计）
  const stats = computed(() => {
    let undoable = 0, undone = 0, deletes = 0
    for (const o of ops.value) {
      if (o.undone) undone++
      else if (o.type === 'delete') deletes++
      else undoable++
    }
    return { all: ops.value.length, undoable, undone, deletes }
  })

  // 当前筛选+搜索下展示的列表（renderHistory 的 shown 循环）
  const shown = computed(() => ops.value.filter((o) => historyMatches(o, filter.value, query.value)))

  // undoOp（js:7636）：确认框带 checkbox「遇见错误时继续撤销其余项目」→ continue_error=1；
  // 成功后 loadHistory + reloadSongs；部分失败 appAlert（前 5 项文案照抄）。
  async function undoOp(id) {
    if (undoingId.value !== null) return
    const ok = await appConfirm('确认撤销这条操作？', {
      title: '撤销操作',
      okText: '撤销',
      checkbox: { label: '遇见错误时继续撤销其余项目' },
    })
    if (!ok) return
    undoingId.value = id
    const contErr = appDialogChecked()
    // 进度条复位（照抄 f0/p0/i0 初始化）
    undoSeen = false
    undoProgress.value = { visible: true, pct: 0, info: '准备中...' }
    // undoPoll（js:7657）：running → 更新条并置 seen；done&&seen → 更新条并结束
    undoPoll.start(
      () => api('/api/undo/progress').then(json).then((st) => {
        if (st.running) { undoSeen = true; undoBarUpdate(st) }
        else if (st.done && undoSeen) undoBarUpdate(st)
        return { done: !!(st.done && undoSeen), data: st }
      }),
      { onDone: () => { undoProgress.value.visible = false } }
    )
    const url = '/api/undo?id=' + encodeURIComponent(id) + (contErr ? '&continue_error=1' : '')
    try {
      const j = await json(await api(url))
      if (j.error) throw new Error(j.error)
      undoPoll.stop()
      undoProgress.value.pct = 100
      undoProgress.value.visible = false
      const errs = j.undo_errors || []
      let msg = '已撤销操作 #' + id
      if (errs.length) msg += '，' + errs.length + ' 项失败（已继续其余）'
      setStatus(msg)
      if (errs.length) {
        let txt = errs.slice(0, 5).join('；')
        if (errs.length > 5) txt += '；...还有 ' + (errs.length - 5) + ' 项'
        appAlert('部分项目撤销失败：' + txt, { title: '撤销结果' })
      }
      await loadHistory(true)
      useSongsStore().reload()
    } catch (e) {
      // 400「该操作已经撤销过」/ 409「撤销正在进行中，请稍候再试」由服务端文案经 json() 抛出
      undoPoll.stop()
      undoProgress.value.visible = false
      appAlert('撤销失败: ' + ((e && e.message) || e))
    } finally {
      undoingId.value = null
    }
  }

  // historyClear（js:7505）：appConfirm 后 POST；文案照抄
  async function historyClear() {
    if (clearing.value) return
    const ok = await appConfirm('确认清空全部操作记录？\n（仅删除记录；回收站中的文件不受影响，仍按保留期自动清理或手动清空）', {
      title: '清空操作历史',
      danger: true,
      okText: '清空',
    })
    if (!ok) return
    clearing.value = true
    try {
      const j = await json(await api('/api/history/clear', { method: 'POST' }))
      showToast('操作历史已清空（' + (j.deleted_operations || 0) + ' 条）')
      setStatus('操作历史已清空')
      await loadHistory(true)
    } catch (e) {
      appAlert('清空操作历史失败: ' + ((e && e.message) || e))
    } finally {
      clearing.value = false
    }
  }

  return {
    ops, filter, query, total, hasMore, open, loading, loadError,
    undoProgress, stats, shown, clearing, undoingId,
    loadHistory, openModal, closeModal, undoOp, historyClear,
  }
})