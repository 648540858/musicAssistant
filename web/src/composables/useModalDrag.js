// 弹窗拖拽 + 滚动穿透拦截（原 modalDragState/modalScrollChain js:2153-2256 移植）。
// 基于 DOM 选择器的全局监听：与原版行为一致，作用于所有 Teleport 到 body 的弹窗
// （.modal / .player-modal / .scrape-modal 的 .modal-head / .player-topbar 拖拽手柄）。
// 在 App 根组件 onMounted 安装一次。

const modalDragMargin = 8
let modalDragState = null
let modalZTop = 90

// raiseModalOverlay：后打开的弹窗盖在先打开的上面（确认框 600 / 登录失效框 700 之下）。
export function raiseModalOverlay(el) {
  if (!el || !el.classList || el.classList.contains('hidden')) return
  if (modalZTop >= 590) modalZTop = 90
  modalZTop++
  el.style.zIndex = String(modalZTop)
}

function resetModalDrag(box) {
  if (!box) return
  box._dragDx = 0
  box._dragDy = 0
  box.style.transform = ''
  box.style.left = ''
  box.style.top = ''
  box.classList.remove('modal-dragging')
}

function clampModalDrag(box, dx, dy) {
  if (!box) return { dx: 0, dy: 0 }
  // 用相对定位 left/top 拖动，避免 transform 合成层导致文字发糊。
  const prevLeft = box.style.left
  const prevTop = box.style.top
  box.style.left = ''
  box.style.top = ''
  const rect = box.getBoundingClientRect()
  box.style.left = prevLeft
  box.style.top = prevTop
  if (!rect || rect.width <= 0 || rect.height <= 0) return { dx, dy }
  const vw = window.innerWidth || document.documentElement.clientWidth || 0
  const vh = window.innerHeight || document.documentElement.clientHeight || 0
  const m = modalDragMargin
  let left = rect.left + dx
  let top = rect.top + dy
  if (rect.width <= vw - m * 2) {
    if (left < m) left = m
    if (left + rect.width > vw - m) left = vw - m - rect.width
  } else {
    left = (vw - rect.width) / 2
  }
  if (rect.height <= vh - m * 2) {
    if (top < m) top = m
    if (top + rect.height > vh - m) top = vh - m - rect.height
  } else {
    top = (vh - rect.height) / 2
  }
  return { dx: left - rect.left, dy: top - rect.top }
}

function applyModalDrag(box, dx, dy) {
  const c = clampModalDrag(box, dx, dy)
  // 取整到整像素，避免亚像素定位造成文字发虚。
  const rx = Math.round(c.dx)
  const ry = Math.round(c.dy)
  box._dragDx = rx
  box._dragDy = ry
  box.style.left = rx === 0 ? '' : rx + 'px'
  box.style.top = ry === 0 ? '' : ry + 'px'
  return { dx: rx, dy: ry }
}

function clampAllModalDrags() {
  const overlays = document.querySelectorAll('.modal:not(.hidden),.player-modal:not(.hidden),.scrape-modal:not(.hidden),.playlist-panel:not(.hidden)')
  for (const overlay of overlays) {
    const box = overlay.querySelector('.modal-box,.scrape-box,.player-box')
    if (!box) continue
    const dx = Number(box._dragDx) || 0
    const dy = Number(box._dragDy) || 0
    if (dx !== 0 || dy !== 0) applyModalDrag(box, dx, dy)
  }
}

function onModalDragMove(ev) {
  const st = modalDragState
  if (!st) return
  if (st.pointerId !== undefined && ev.pointerId !== undefined && ev.pointerId !== st.pointerId) return
  const ndx = st.baseDx + (ev.clientX - st.startX)
  const ndy = st.baseDy + (ev.clientY - st.startY)
  applyModalDrag(st.box, ndx, ndy)
  if (ev.cancelable) ev.preventDefault()
}

function onModalDragEnd(ev) {
  const st = modalDragState
  if (!st) return
  if (ev && st.pointerId !== undefined && ev.pointerId !== undefined && ev.pointerId !== st.pointerId) return
  try { if (st.handle && st.handle.releasePointerCapture) st.handle.releasePointerCapture(st.pointerId) } catch (e) { /* noop */ }
  st.box.classList.remove('modal-dragging')
  document.body.classList.remove('modal-drag-active')
  modalDragState = null
  window.removeEventListener('pointermove', onModalDragMove)
  window.removeEventListener('pointerup', onModalDragEnd)
  window.removeEventListener('pointercancel', onModalDragEnd)
}

// modalScrollChain：弹窗打开时阻止滚动事件穿透到主页面（可滚动区域靠
// overscroll-behavior:contain 在边界处截断）。
function modalScrollChain(e) {
  const ov = e.target.closest && e.target.closest('.modal:not(.hidden),.player-modal:not(.hidden),.scrape-modal:not(.hidden),.playlist-panel:not(.hidden)')
  if (!ov) return
  let el = e.target
  let scrollable = false
  while (el && el !== document.body) {
    const cs = getComputedStyle(el)
    const oy = cs.overflowY
    const ox = cs.overflowX
    const canScrollY = (oy === 'auto' || oy === 'scroll') && el.scrollHeight > el.clientHeight + 1
    const canScrollX = (ox === 'auto' || ox === 'scroll') && el.scrollWidth > el.clientWidth + 1
    if (canScrollY || canScrollX) { scrollable = true; break }
    el = el.parentElement
  }
  if (!scrollable) e.preventDefault()
}

export function installModalDrag() {
  document.addEventListener('pointerdown', (ev) => {
    if (!ev || (ev.button !== undefined && ev.button !== 0)) return
    const target = ev.target
    if (!target || !target.closest) return
    if (target.closest('button,input,select,textarea,a,label,summary,[data-no-drag]')) return
    const handle = target.closest('.modal-head,.fn-modal-head,.player-topbar')
    if (!handle) return
    const box = handle.closest('.modal-box,.scrape-box,.player-box')
    if (!box) return
    const overlay = box.closest('.modal,.scrape-modal,.player-modal')
    if (!overlay || overlay.classList.contains('hidden')) return
    const baseDx = Number(box._dragDx) || 0
    const baseDy = Number(box._dragDy) || 0
    const c = applyModalDrag(box, baseDx, baseDy)
    if (ev.cancelable) ev.preventDefault()
    modalDragState = { box, handle, pointerId: ev.pointerId, startX: ev.clientX, startY: ev.clientY, baseDx: c.dx, baseDy: c.dy }
    box.classList.add('modal-dragging')
    document.body.classList.add('modal-drag-active')
    try { if (handle.setPointerCapture) handle.setPointerCapture(ev.pointerId) } catch (e) { /* noop */ }
    window.addEventListener('pointermove', onModalDragMove, { passive: false })
    window.addEventListener('pointerup', onModalDragEnd)
    window.addEventListener('pointercancel', onModalDragEnd)
  }, { passive: false })

  document.addEventListener('wheel', modalScrollChain, { passive: false })
  document.addEventListener('touchmove', modalScrollChain, { passive: false })
  window.addEventListener('resize', clampAllModalDrags)
}

// 弹窗首次显示时重置拖拽偏移（原 wasHidden → resetModalDrag 语义）。
export function resetDragOnShow(boxEl) {
  resetModalDrag(boxEl)
}
