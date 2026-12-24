<script setup>
// 应用根组件（对应原 .app-layout 骨架，web.go body() 移植进行中）。
// 当前阶段：全局基建已就绪（弹窗拖拽/层叠、Toast、确认框、网关登录失效弹窗、主题）。
import { onMounted } from 'vue'
import { installModalDrag } from './composables/useModalDrag.js'
import { initTheme } from './composables/useTheme.js'
import { statusText } from './composables/useToast.js'
import ToastHost from './components/ToastHost.vue'
import AppDialog from './components/AppDialog.vue'
import GatewayAuthModal from './components/GatewayAuthModal.vue'

onMounted(() => {
  initTheme()
  installModalDrag()
})
</script>

<template>
  <div class="app-layout">
    <div class="main-content">
      <header class="toolbar">
        <span class="brand">音乐助手</span>
      </header>
      <div id="status" class="status">{{ statusText }}</div>
      <main>
        <p class="muted">基础层就绪：弹窗框架 / Toast / 确认框 / 轮询 / 主题。视图移植进行中。</p>
      </main>
    </div>
  </div>
  <ToastHost />
  <AppDialog />
  <GatewayAuthModal />
</template>
