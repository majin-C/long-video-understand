<script setup>
import { computed, onMounted, ref } from 'vue'
import { ChevronRight, Cpu } from '@lucide/vue'
import { apiRequest, requireSuccess } from '../api.js'
import AppDialog from './AppDialog.vue'

const props = defineProps({ user: Object })
const emit = defineEmits(['saved', 'login'])
const open = ref(false)
const saved = ref(null)
const draft = ref(null)
const busy = ref(false)
const error = ref('')

// 每次打开从服务端读取本人配置。密码输入从空值开始，避免跨账号或取消后残留。
const needsKey = computed(() => {
  if (saved.value?.mode !== 'custom' || !saved.value?.hasKey) return true
  try {
    return new URL(draft.value.baseURL).origin !== new URL(saved.value.baseURL).origin
  } catch {
    return true
  }
})

async function load() {
  busy.value = true
  error.value = ''
  try {
    saved.value = (await (await requireSuccess(await apiRequest('/models'))).json()).chat
    draft.value = { mode: saved.value.mode, baseURL: saved.value.baseURL || '', name: saved.value.mode === 'custom' ? saved.value.name : '', apiKey: '' }
  } catch (problem) {
    error.value = problem.message
  } finally {
    busy.value = false
  }
}
onMounted(() => { if (props.user) load() })

function edit() {
  if (!props.user) { emit('login'); return }
  open.value = true
  draft.value = null
  load()
}

function close() {
  if (busy.value) return
  open.value = false
  draft.value = null
}

async function save() {
  busy.value = true
  error.value = ''
  try {
    const chat = draft.value.mode === 'platform' ? { mode: 'platform' } : draft.value
    const response = await requireSuccess(await apiRequest('/models', {
      method: 'PUT', redirect: 'error', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ chat })
    }))
    saved.value = (await response.json()).chat
    open.value = false
    draft.value = null
    emit('saved')
  } catch (problem) {
    error.value = problem.message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <button class="setting-row model-entry" aria-label="模型设置" @click="edit">
    <span class="setting-name"><Cpu />AI 总结模型</span>
    <span class="model-value"><span class="truncate">{{ saved?.name || '设置' }}</span><ChevronRight :size="18" /></span>
  </button>
  <AppDialog v-if="open" title="AI 总结模型" class="model-dialog" @close="close">
    <form v-if="draft" class="model-form" autocomplete="off" @submit.prevent="save">
      <label class="setting-row"><span>使用平台默认</span>
        <input type="checkbox" :checked="draft.mode === 'platform'" :disabled="busy"
          @change="draft.mode = $event.target.checked ? 'platform' : 'custom'; draft.apiKey = ''" />
      </label>
      <template v-if="draft.mode === 'custom'">
        <label class="form-field">API 根地址<input v-model.trim="draft.baseURL" type="url" required placeholder="https://api.example.com/v1" :disabled="busy" /></label>
        <label class="form-field">模型名称<input v-model.trim="draft.name" required :disabled="busy" /></label>
        <label class="form-field">API Key<input v-model.trim="draft.apiKey" type="password" :required="needsKey" autocomplete="new-password"
          :placeholder="needsKey ? '填写个人密钥' : '留空保留现有密钥'" :disabled="busy" /></label>
      </template>
      <p v-else-if="saved.mode === 'platform'" class="hint">{{ saved.name }}</p>
      <p v-if="error" class="error-text" role="alert">{{ error }}</p>
      <div class="dialog-actions"><button type="button" class="outline" :disabled="busy" @click="close">取消</button><button class="primary" :disabled="busy">保存</button></div>
    </form>
    <p v-else-if="busy" role="status">正在读取配置…</p>
    <div v-else role="alert">{{ error }} <button class="text-button" @click="load">重试</button></div>
  </AppDialog>
</template>

<style scoped>
.model-value { display: flex; align-items: center; min-width: 0; gap: 8px; }
.model-dialog { width: 540px; }
.model-form { display: grid; gap: 14px; }
input[type="checkbox"] { width: auto; height: auto; }
</style>
