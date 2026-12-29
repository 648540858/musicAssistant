// 确认/提示对话框（原 openAppDialog/closeAppDialog/appConfirm/appAlert js:2268-2330 移植）。
// Promise 化单槽 API：新对话框打开时旧的 resolve(false)。
import { reactive } from 'vue'

export const dialogState = reactive({
  open: false,
  title: '确认',
  message: '',
  okText: '确认',
  cancelText: '取消',
  danger: false,
  mode: 'confirm', // confirm | alert
  checkbox: null, // { label, checked }
  extraText: '', // 第三个操作按钮（如「彻底删除」）；点击 = 确认并标记 extra
  extraDanger: false,
})

let dialogResolve = null
let extraChosen = false

export function openAppDialog(opts) {
  opts = opts || {}
  return new Promise((resolve) => {
    if (dialogResolve) {
      const prev = dialogResolve
      dialogResolve = null
      prev(false)
    }
    dialogResolve = resolve
    dialogState.open = true
    dialogState.mode = opts.mode || 'confirm'
    dialogState.title = opts.title || (opts.mode === 'alert' ? '提示' : '确认')
    dialogState.message = String(opts.message || '')
    dialogState.okText = opts.okText || (opts.mode === 'alert' ? '知道了' : '确认')
    dialogState.cancelText = opts.cancelText || '取消'
    dialogState.danger = !!opts.danger
    dialogState.checkbox = opts.checkbox ? { label: opts.checkbox.label || '', checked: !!opts.checkbox.checked } : null
    extraChosen = false
    dialogState.extraText = opts.extraText || ''
    dialogState.extraDanger = !!opts.extraDanger
  })
}

// appDialogChecked()：确认框 checkbox 被勾选，或「彻底删除」附加按钮被点击
// （extraChosen，由 AppDialog.vue 经 closeDialogExtra() 标记；每次开弹窗重置）。
// 撤销确认框「遇见错误时继续撤销其余项目」→ continue_error=1（checkbox 路径）。
export function appDialogChecked() {
  return !!(extraChosen || (dialogState.checkbox && dialogState.checkbox.checked))
}

// closeDialog(result)：由 AppDialog.vue 调用；resolve(true/false)（与原 closeAppDialog 一致）。
export function closeDialog(result) {
  const r = dialogResolve
  dialogResolve = null
  dialogState.open = false
  if (r) r(!!result)
}

// closeDialogExtra()：由 AppDialog.vue 的附加按钮（如「彻底删除」）调用；
// resolve(true) 并标记 extraChosen（appDialogChecked() 返回 true）。
export function closeDialogExtra() {
  extraChosen = true
  closeDialog(true)
}

export function appConfirm(message, opts) {
  opts = opts || {}
  return openAppDialog({ mode: 'confirm', title: opts.title || '确认', message, okText: opts.okText || '确认', cancelText: opts.cancelText || '取消', danger: !!opts.danger, checkbox: opts.checkbox, extraText: opts.extraText || '', extraDanger: !!opts.extraDanger })
}

export function appAlert(message, opts) {
  opts = opts || {}
  return openAppDialog({ mode: 'alert', title: opts.title || '提示', message, okText: opts.okText || '知道了' })
}
