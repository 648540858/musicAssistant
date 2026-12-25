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
})

let dialogResolve = null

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
  })
}

// appDialogChecked()：确认框 checkbox 是否被勾选（原 appDialogChecked js:2267 移植；
// 撤销确认框「遇见错误时继续撤销其余项目」→ continue_error=1）。
// AppDialog.vue 关闭时把勾选状态写回 dialogState.checkbox.checked。
export function appDialogChecked() {
  return !!(dialogState.checkbox && dialogState.checkbox.checked)
}

// closeDialog(result)：由 AppDialog.vue 调用；resolve(true/false)（与原 closeAppDialog 一致）。
export function closeDialog(result) {
  const r = dialogResolve
  dialogResolve = null
  dialogState.open = false
  if (r) r(!!result)
}

export function appConfirm(message, opts) {
  opts = opts || {}
  return openAppDialog({ mode: 'confirm', title: opts.title || '确认', message, okText: opts.okText || '确认', cancelText: opts.cancelText || '取消', danger: !!opts.danger, checkbox: opts.checkbox })
}

export function appAlert(message, opts) {
  opts = opts || {}
  return openAppDialog({ mode: 'alert', title: opts.title || '提示', message, okText: opts.okText || '知道了' })
}
