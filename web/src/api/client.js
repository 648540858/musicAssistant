// API 客户端：从原内嵌 js() 移植（internal/app/web.go 的 api() 包装器）。
// base 计算兼容 fnOS iframe 网关部署（路由前缀挂在 pathname 上）。

export const base = window.location.pathname.replace(/\/$/, '')

let gatewayAuthExpiredShown = false

function showGatewayAuthExpired() {
  if (gatewayAuthExpiredShown) return
  gatewayAuthExpiredShown = true
  // 网关登录态失效：提示重新登录（原 showGatewayAuthExpired 行为，后续阶段完善）。
  console.warn('[musicassistant] 网关登录态失效，请刷新页面重新登录')
}

// api(path, opts)：fetch 包装。
// - 默认 cache:no-store
// - JSON 响应直接返回 Response
// - 非 JSON 响应：识别 "invalid token"（网关登录失效）并挂起；其余包装为 502 错误 JSON
export function api(path, opts) {
  return fetch(base + path, Object.assign({ cache: 'no-store' }, opts || {})).then(function (r) {
    var ct = ''
    try { ct = (r.headers.get('content-type') || '').toLowerCase() } catch (e) {}
    if (ct.indexOf('application/json') >= 0) return r
    return r.clone().text().then(function (txt) {
      var t = String(txt || '').trim()
      if (/^invalid token$/i.test(t) || (/invalid token/i.test(t) && t.length < 4096)) {
        showGatewayAuthExpired()
        return new Promise(function () {})
      }
      var msg = '服务响应异常（HTTP ' + r.status + '）'
      if (r.ok) msg = '服务返回了非 JSON 响应（HTTP ' + r.status + '）'
      return new Response(JSON.stringify({ error: msg }), {
        status: r.ok ? 502 : r.status,
        statusText: r.statusText || '',
        headers: { 'Content-Type': 'application/json; charset=utf-8' },
      })
    })
  })
}

// json(r)：Response → JSON，失败时抛出带 error 字段的错误。
export async function json(r) {
  return r.json().then(function (j) {
    if (!r.ok) throw new Error(j.error || ('HTTP ' + r.status))
    return j
  })
}
