// Toast：全局单例（原 showToast js:2101 移植）。2.2s 自动隐藏。
import { ref } from 'vue'

export const toastMsg = ref('')
export const toastShow = ref(false)

let toastTimer = null

export function showToast(msg) {
  toastMsg.value = String(msg || '')
  toastShow.value = true
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { toastShow.value = false }, 2200)
}

// 状态栏文本（原 setStatus js:2099 移植）。
export const statusText = ref('')
export function setStatus(t) { statusText.value = String(t) }
