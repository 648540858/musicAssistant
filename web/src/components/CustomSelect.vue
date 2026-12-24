<script setup>
// 自定义下拉（原 initCustomSelect/positionCustomMenu/closeAllCustomSelects js:3756-3850 移植）。
// 支持单组（筛选）与双组（排序：字段×方向）；菜单定位考虑视口边界（下方放不下则翻到上方）。
// 保持原类名（.custom-select*），样式由 global.css 提供。
import { ref, computed, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'

const props = defineProps({
  // 分组定义：[{ key, options: [{ value, label }] }]；单组时 key 可为 ''
  groups: { type: Array, required: true },
  // 当前值：单组 → 字符串；多组 → { [key]: value }
  modelValue: { type: [String, Object], default: '' },
  title: { type: String, default: '' },
})

const emit = defineEmits(['update:modelValue', 'change'])

const open = ref(false)
const menuRef = ref(null)
const triggerRef = ref(null)

function valueFor(key) {
  if (typeof props.modelValue === 'object' && props.modelValue !== null) return props.modelValue[key] || ''
  return props.groups.length === 1 ? String(props.modelValue || '') : ''
}

// 组合标签：各组选中项 label 以 " · " 连接（原 sortLabel "歌名 · 升序" 语义）
const label = computed(() => {
  const parts = []
  for (const g of props.groups) {
    const sel = g.options.find((o) => o.value === valueFor(g.key))
    if (sel) parts.push(sel.label)
  }
  return parts.join(' · ') || ''
})

function closeMenu() {
  open.value = false
}

function onTriggerClick() {
  if (open.value) { closeMenu(); return }
  closeMenu()
  open.value = true
}

function onSelect(g, opt) {
  // 更新对应组的值并冒泡（多组：合并对象；单组：字符串）
  let next
  if (props.groups.length > 1) {
    next = Object.assign({}, props.modelValue || {})
    next[g.key] = opt.value
  } else {
    next = opt.value
  }
  emit('update:modelValue', next)
  emit('change', next)
  closeMenu()
}

function positionMenu() {
  // 原 positionCustomMenu：菜单宽 ≥ trigger 宽且 ≥170，视口右/下边界钳制，放不下翻上方
  const trigger = triggerRef.value
  const menu = menuRef.value
  if (!trigger || !menu) return
  const rect = trigger.getBoundingClientRect()
  const vw = window.innerWidth || document.documentElement.clientWidth || 0
  const vh = window.innerHeight || document.documentElement.clientHeight || 0
  const menuW = Math.max(rect.width, 170)
  const maxW = vw - 16
  menu.style.width = Math.round(Math.min(menuW, maxW)) + 'px'
  const mh = menu.offsetHeight
  let left = rect.left
  if (left + menuW > vw - 8) left = vw - 8 - menuW
  if (left < 8) left = 8
  let top = rect.bottom + 6
  if (top + mh > vh - 8) {
    const above = rect.top - mh - 6
    top = above >= 8 ? above : Math.max(8, vh - 8 - mh)
  }
  menu.style.left = Math.round(left) + 'px'
  menu.style.top = Math.round(top) + 'px'
}

function onOutsideClick(ev) {
  if (!open.value) return
  const root = triggerRef.value
  if (root && root.contains(ev.target)) return
  if (menuRef.value && menuRef.value.contains(ev.target)) return
  closeMenu()
}

function onKey(ev) {
  if (ev.key === 'Escape') closeMenu()
}

onMounted(() => {
  document.addEventListener('click', onOutsideClick, true)
  document.addEventListener('keydown', onKey)
})
onBeforeUnmount(() => {
  document.removeEventListener('click', onOutsideClick, true)
  document.removeEventListener('keydown', onKey)
})

// 菜单打开后定位（nextTick 确保 DOM 已渲染）
watch(open, async (v) => {
  if (v) { await nextTick(); positionMenu() }
})
</script>

<template>
  <span class="custom-select" :class="{ open }" :title="title">
    <slot name="icon"></slot>
    <button ref="triggerRef" type="button" class="custom-select-trigger" :aria-expanded="open ? 'true' : 'false'" aria-haspopup="listbox" @click="onTriggerClick">
      <span class="custom-select-label">{{ label }}</span>
      <svg class="custom-select-arrow" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6" /></svg>
    </button>
    <div ref="menuRef" v-show="open" class="custom-select-menu" role="listbox">
      <template v-for="(g, gi) in groups" :key="g.key">
        <div v-if="gi > 0" class="custom-select-divider" role="separator"></div>
        <button v-for="opt in g.options" :key="opt.value" type="button" class="custom-select-option"
          :class="{ selected: opt.value === valueFor(g.key) }" :aria-selected="opt.value === valueFor(g.key) ? 'true' : 'false'"
          role="option" @click="onSelect(g, opt)">{{ opt.label }}</button>
      </template>
    </div>
  </span>
</template>
