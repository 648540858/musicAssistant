<script setup>
// 网关登录态失效弹窗（原 #gatewayAuthModal js:2061-2076 移植）。z-index 700（最高层）。
import { gatewayAuthOpen, reloadAfterGatewayAuthExpired } from '../composables/useGatewayAuth.js'
</script>

<template>
  <Teleport to="body">
    <div id="gatewayAuthModal" class="modal gateway-auth-modal" :class="{ hidden: !gatewayAuthOpen }" style="z-index:700">
      <div class="modal-box gateway-auth-box">
        <div class="modal-head"><span>登录状态已失效</span></div>
        <div class="modal-body">
          <div class="gateway-auth-body">
            <div class="gateway-auth-icon">!</div>
            <div class="app-dialog-message">飞牛登录状态已失效，当前页面的请求无法继续。请刷新页面后重新使用。</div>
          </div>
          <div class="modal-actions app-dialog-actions">
            <button class="primary" @click="reloadAfterGatewayAuthExpired">刷新页面</button>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
