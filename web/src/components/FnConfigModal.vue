<script setup>
// 飞牛音乐配置弹窗（原 web.go openFnConfigModal js:3018-3059 移植）。
// 全部状态与登录逻辑在 stores/fnmusic.js（openConfig/configLogin），本组件只做模板绑定。

import ModalShell from './ModalShell.vue'
import { useFnMusicStore } from '../stores/fnmusic.js'

const fnStore = useFnMusicStore()
</script>

<template>
  <ModalShell :open="fnStore.configOpen" title="飞牛音乐配置" overlay-class="modal" @close="fnStore.configOpen = false">
    <template #body>
      <div v-if="fnStore.configLoading" class="fn-loading"><span class="ma-spinner"></span> 加载配置...</div>
      <div v-else-if="fnStore.configError" class="fn-error">{{ fnStore.configError }}</div>
      <div v-else class="fn-config-form">
        <div class="fn-config-note"><strong>请配置飞牛音乐账户信息</strong></div>
        <div class="fn-config-note">使用飞牛音乐<strong>独立账号</strong>登录；登录过期后会自动使用保存的账号密码重新登录。</div>
        <div class="fn-config-note">服务器：<strong>{{ fnStore.configUrl }}</strong>（自动使用当前服务器，无需填写）</div>
        <label>账号<input id="fnCfgUser" v-model="fnStore.configUser" placeholder="飞牛音乐独立账号"></label>
        <label>密码<input id="fnCfgPass" type="password" v-model="fnStore.configPass" :placeholder="fnStore.configHasPassword ? '已保存，留空保持不变' : '请输入密码'"></label>
        <div class="fn-error" v-if="fnStore.configLastError">最近错误: {{ fnStore.configLastError }}</div>
        <div class="modal-actions">
          <button id="fnCfgSaveBtn" class="primary" :disabled="fnStore.configLoggingIn" :aria-busy="fnStore.configLoggingIn" @click="fnStore.configLogin()"><span v-if="fnStore.configLoggingIn" class="ma-spinner"></span><i v-else class="iconfont ri-save-line"></i> {{ fnStore.configLoggingIn ? '登录中...' : '登录' }}</button>
          <span id="fnCfgHint" class="scrape-hint" v-if="fnStore.configHint">{{ fnStore.configHint }}</span>
        </div>
      </div>
    </template>
  </ModalShell>
</template>

<style scoped>
.fn-config-form { display: flex; flex-direction: column; gap: 8px; max-width: 560px; }
.fn-config-form label { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--muted); }
.fn-config-form input { width: 100%; background: var(--input); color: var(--text); border: 1px solid var(--border3); border-radius: 10px; padding: 8px 10px; font-size: 13px; outline: none; }
.fn-config-note { font-size: 12px; color: var(--muted); line-height: 1.6; }
</style>