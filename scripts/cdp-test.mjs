// CDP 端到端冒烟测试：headless Chrome 打开 Vue 前端，逐个点击工具栏按钮，
// 检查对应弹窗是否打开（.modal:not(.hidden)），收集控制台错误。
// 用法：node scripts/cdp-test.mjs [baseUrl]

const BASE = process.argv[2] || 'http://127.0.0.1:5174/'
const DEBUG_PORT = 9222

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function connect(wsUrl) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(wsUrl)
    let id = 0
    const pending = new Map()
    const events = []
    ws.addEventListener('open', () => {
      const send = (method, params = {}, sessionId) => {
        return new Promise((resolve, reject) => {
          const msg = { id: ++id, method, params }
          if (sessionId) msg.sessionId = sessionId
          pending.set(msg.id, { resolve, reject, method })
          ws.send(JSON.stringify(msg))
        })
      }
      ws.addEventListener('message', (ev) => {
        const m = JSON.parse(ev.data)
        console.error('WS RECV id=' + m.id, m.method || 'resp', m.error ? 'ERR' : (m.result ? 'OK' : 'NONE'))
        if (m.id && pending.has(m.id)) {
          const p = pending.get(m.id)
          pending.delete(m.id)
          if (m.error) { console.error('CDP ERROR for', p.method, JSON.stringify(m.error).slice(0, 300)); p.reject(new Error(JSON.stringify(m.error))) }
          else { if (!m.result) console.error('CDP EMPTY RESULT for', p.method, JSON.stringify(m).slice(0, 300)); p.resolve(m.result) }
        } else if (m.method) {
          events.push(m)
        }
      })
      resolve({ send, events })
    })
    ws.addEventListener('error', reject)
  })
}

const logs = []
async function main() {
  // 启动 chrome（由外部 shell 启动更稳妥；这里假设已带 --remote-debugging-port 启动）
  const targets = await (await fetch(`http://127.0.0.1:${DEBUG_PORT}/json/list`)).json()
  const page = targets.find((t) => t.type === 'page')
  const { send, events } = await connect(page.webSocketDebuggerUrl)

  await send('Runtime.enable')
  await send('Log.enable')
  await send('Page.enable')
  await send('Page.navigate', { url: BASE })
  await sleep(2500)

  const results = []
  const clickAndCheck = async (btnId, expectTitlePart, settleMs = 1200) => {
    const clicked = await send('Runtime.evaluate', {
      expression: `(() => { const b = document.getElementById('${btnId}'); if (!b) return 'NO_BTN'; b.click(); return 'OK'; })()`,
    })
    await sleep(settleMs)
    const modal = await send('Runtime.evaluate', {
      expression: `(() => { const ms = [...document.querySelectorAll('.modal:not(.hidden)')]; if (!ms.length) return 'NO_MODAL'; return ms.map(m => (m.querySelector('.modal-head')?.textContent || '').trim()).join('|'); })()`,
    })
    const val = modal.result?.result?.value ?? modal.result?.value
    const ok = String(val).includes(expectTitlePart)
    results.push(`${btnId} → modal=[${val}] expect~${expectTitlePart} ${ok ? 'PASS' : 'FAIL'}`)
    return ok
  }

  // 主流程冒烟：设置 / 统计 / 回收站 / 整理 / 重复检测 / 批量打标 / 飞牛音乐
  const closeAll = async () => {
    await send('Runtime.evaluate', { expression: `document.querySelectorAll('.modal:not(.hidden)').forEach(m => { const x = m.querySelector('.modal-close-x'); if (x) x.click(); else m.classList.add('hidden'); })` })
    await sleep(500)
  }
  await clickAndCheck('settingsBtn', '设置', 1500)
  await closeAll()
  await clickAndCheck('statsBtn', '统计', 1500)
  await closeAll()
  await clickAndCheck('trashBtn', '回收站', 1500)
  await closeAll()
  await clickAndCheck('organizeBtn', '整理', 1500)
  await closeAll()
  await clickAndCheck('batchBtn', '刮削', 1500)
  await closeAll()
  await clickAndCheck('toolsBtn', '重复', 2500)
  await closeAll()
  await clickAndCheck('fnPlaylistBtn', '飞牛', 1500)
  await closeAll()

  // 歌曲卡片交互：点第一张卡片的编辑按钮 → 编辑弹窗
  await send('Runtime.evaluate', { expression: `(() => { const b = document.querySelector('.song-card .edit-btn') || document.querySelector('.edit-btn'); if (b) b.click(); return b ? 'OK' : 'NO_EDIT_BTN'; })()` })
  await sleep(1500)
  const editModal = await send('Runtime.evaluate', { expression: `(() => { const ms = [...document.querySelectorAll('.modal:not(.hidden)')]; return ms.length ? ms.map(m => (m.querySelector('.modal-head')?.textContent || '').trim()).join('|') : 'NO_MODAL'; })()` })
  results.push(`edit-btn → modal=[${editModal.result?.result?.value ?? editModal.result?.value}]`)

  // 控制台错误收集
  const consoleErrors = events.filter((e) => e.method === 'Runtime.consoleAPICalled' && (e.params.type === 'error' || e.params.type === 'warning'))
  const logErrors = events.filter((e) => e.method === 'Log.entryAdded' && (e.params.entry.level === 'error' || e.params.entry.level === 'warning'))
  for (const e of consoleErrors) logs.push('CONSOLE ' + e.params.type + ': ' + (e.params.args || []).map((a) => a.value ?? a.description ?? '').join(' '))
  for (const e of logErrors) logs.push('LOG ' + e.params.entry.level + ': ' + e.params.entry.text + (e.params.entry.url ? ' URL=' + e.params.entry.url : ''))

  console.log(results.join('\n'))
  console.log('--- console/log issues ---')
  console.log(logs.length ? logs.slice(0, 20).join('\n') : '(none)')
  process.exit(0)
}
main().catch((e) => { console.error('FATAL', e); process.exit(1) })