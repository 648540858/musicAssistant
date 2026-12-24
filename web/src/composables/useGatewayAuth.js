// 网关登录态失效（原 showGatewayAuthExpired/reloadAfterGatewayAuthExpired js:2061-2076 移植）。
// api() 检测到 "invalid token" 响应时触发；弹窗提供「刷新页面」按钮。
import { ref } from 'vue'

export const gatewayAuthOpen = ref(false)
export const gatewayAuthShown = { flag: false }

export function showGatewayAuthExpired() {
  if (gatewayAuthShown.flag) return
  gatewayAuthShown.flag = true
  gatewayAuthOpen.value = true
}

export function reloadAfterGatewayAuthExpired() {
  try {
    if (window.top && window.top !== window && window.top.location && window.top.location.origin === window.location.origin) {
      window.top.location.reload()
      return
    }
  } catch (e) { /* 跨域 iframe：降级本页刷新 */ }
  try { window.location.reload() } catch (e) { window.location.href = window.location.href }
}
