// 主题管理（原 applyTheme/initHostTheme/getTrimSDK js:7419-7945 移植）。
// 优先级：飞牛宿主 SDK（os/theme 事件）> 系统 prefers-color-scheme。
// 机制：html[data-theme="dark"|"light"] + CSS 变量整组覆盖（global.css 已含两段）。
import { ref } from 'vue'
import { base } from '../api/client.js'

export const theme = ref(document.documentElement.dataset.theme || 'dark')

export function applyTheme(t) {
  theme.value = t
  document.documentElement.dataset.theme = t
  document.documentElement.style.colorScheme = t
}

let trimSDKPromise = null
let hostThemeBound = false

// getTrimSDK()：惰性加载飞牛宿主 SDK（/trim-web-app.js，由 Go 服务托管）。
export function getTrimSDK() {
  if (trimSDKPromise) return trimSDKPromise
  trimSDKPromise = new Promise((resolve) => {
    const s = document.createElement('script')
    s.src = base + '/trim-web-app.js'
    s.onload = () => resolve(window.trimWebApp || window.TrimWebApp || null)
    s.onerror = () => resolve(null)
    document.head.appendChild(s)
  })
  return trimSDKPromise
}

// initTheme()：宿主主题优先，回退系统主题监听。App 启动时调用。
export function initTheme() {
  // 先按系统偏好（index.html 内联脚本已设初始值，这里同步 state 与监听）
  const mq = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)')
  const applyFallback = () => applyTheme(mq && mq.matches ? 'light' : 'dark')
  if (mq) {
    const onChange = () => { if (!hostThemeBound) applyFallback() }
    if (mq.addEventListener) mq.addEventListener('change', onChange)
    else if (mq.addListener) mq.addListener(onChange)
  }
  // 飞牛宿主：SDK 可用时订阅 os/theme 事件
  getTrimSDK().then((sdk) => {
    if (!sdk) return
    hostThemeBound = true
    try {
      const cfg = sdk.getPlatformConfig && sdk.getPlatformConfig()
      if (cfg && cfg.theme) applyTheme(cfg.theme === 'light' ? 'light' : 'dark')
      if (sdk.$on) sdk.$on('os/theme', (ev) => {
        const t = (ev && ev.theme) || (ev && ev.detail && ev.detail.theme)
        if (t === 'light' || t === 'dark') applyTheme(t)
      })
    } catch (e) { /* SDK 接口差异：忽略 */ }
  })
}

// 飞牛宿主内嵌时背景透明（html.trim-host 由宿主页面添加；CSS 已含规则）。
export function isTrimHost() {
  return document.documentElement.classList.contains('trim-host')
}
