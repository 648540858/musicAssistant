<script setup>
// 通用弹窗外壳（原 openModal js:2119 的组件化）：遮罩 + modal-box + 标题栏 + 关闭按钮。
// - open 控制显示（hidden class 切换，保留 DOM 以便拖拽/样式一致）
// - 打开时 raiseModalOverlay 层叠 z-index（90 起，确认框 600/登录失效框 700 之下）
// - 拖拽由全局 useModalDrag 监听处理（.modal-head 手柄）
// - body 内容仅在打开时渲染（v-if），避免隐藏弹窗的渲染开销
import { ref, watch } from 'vue'
import { raiseModalOverlay } from '../composables/useModalDrag.js'

const props = defineProps({
  open: { type: Boolean, default: false },
  title: { type: String, default: '' },
  // 遮罩附加类：modal（默认）/ player-modal / scrape-modal 等，决定样式与拖拽手柄识别
  overlayClass: { type: String, default: 'modal' },
  // box 基础类：modal-box（默认）/ player-box / scrape-box（决定拖拽识别与样式）
  boxBaseClass: { type: String, default: 'modal-box' },
  // box 尺寸变体：modal-fixed / modal-full / modal-wide / modal-trash，或自定义
  boxClass: { type: String, default: '' },
  // 自定义标题栏手柄类（如播放器 .player-topbar）：由父组件自行渲染头部时置空
  hasHead: { type: Boolean, default: true },
})

const emit = defineEmits(['close'])

const overlay = ref(null)

// flush: 'post' —— 必须等 DOM 去掉 hidden 类之后再抬高 z-index：
// 默认 pre 冲毁时元素还带 hidden，raiseModalOverlay 会直接 return，后开弹窗被先开弹窗盖住（如设置→操作历史）。
watch(() => props.open, (v) => {
  if (v && overlay.value) raiseModalOverlay(overlay.value)
}, { flush: 'post' })

function onClose() {
  emit('close')
}
</script>

<template>
  <Teleport to="body">
    <div ref="overlay" class="modal" :class="[overlayClass, { hidden: !open }]">
      <div :class="[boxBaseClass, boxClass]">
        <div v-if="hasHead" class="modal-head">
          <span><slot name="title">{{ title }}</slot></span>
          <button class="modal-close-x" title="关闭" aria-label="关闭" @click="onClose"><i class="iconfont ri-close-line"></i></button>
        </div>
        <div class="modal-body" v-if="open">
          <slot name="body"></slot>
        </div>
      </div>
    </div>
  </Teleport>
</template>
