<script setup>
import { reactive, ref } from 'vue'
import { Eye, EyeOff, LoaderCircle } from '@lucide/vue'
import { apiRequest, requireSuccess } from '../api.js'
import AppDialog from './AppDialog.vue'

const emit = defineEmits(['close', 'signed-in'])
const register = ref(false)
const form = reactive({ username: '', password: '', nickname: '' })
const busy = ref(false)
const reveal = ref(false)
const error = ref('')
const notice = ref('')

function changeMode() {
  register.value = !register.value
  error.value = ''
  notice.value = ''
  reveal.value = false
}

// 登录、注册都在 JSON 里返回业务码。注册后保留账号并回到登录表单，
// 仅在后端确认登录成功时将用户信息交给工作台。
async function submit() {
  if (busy.value) return
  error.value = ''
  notice.value = ''
  busy.value = true
  try {
    const response = await apiRequest(register.value ? '/user/register' : '/user/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(form)
    })
    await requireSuccess(response)
    const result = await response.json()
    if (result.code !== 200) throw new Error(result.msg || '账号操作失败')
    if (register.value) {
      changeMode()
      notice.value = '注册成功，请登录'
    } else {
      emit('signed-in', result.userInfo)
    }
  } catch (problem) {
    error.value = problem.message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <!-- 登录标题标明当前应用，注册时沿用操作名称。 -->
  <AppDialog :title="register ? '注册账号' : '登录 FrameMind'" @close="emit('close')">
    <form class="auth-form" @submit.prevent="submit">
      <label class="form-field">
        账号
        <input v-model.trim="form.username" required maxlength="100" placeholder="请输入账号" autocomplete="username" autofocus />
      </label>
      <label v-if="register" class="form-field">
        昵称 <input v-model.trim="form.nickname" maxlength="100" placeholder="选填" autocomplete="nickname" />
      </label>
      <label class="form-field">
        密码
        <span class="password-field">
          <input v-model="form.password" :type="reveal ? 'text' : 'password'" required
            placeholder="请输入密码" :autocomplete="register ? 'new-password' : 'current-password'" />
          <button type="button" class="icon-button" :aria-label="reveal ? '隐藏密码' : '显示密码'" @click="reveal = !reveal">
            <component :is="reveal ? EyeOff : Eye" :size="18" />
          </button>
        </span>
      </label>
      <p v-if="error || notice" :class="error ? 'error-text' : 'success-text'" role="status">{{ error || notice }}</p>
      <button type="submit" :disabled="busy" class="primary">
        <LoaderCircle v-if="busy" class="spin" :size="17" />{{ register ? '注册' : '登录' }}
      </button>
      <p class="auth-toggle">
        {{ register ? '已有账号？' : '还没有账号？' }}
        <button type="button" class="text-button" :disabled="busy" @click="changeMode">{{ register ? '去登录' : '立即注册' }}</button>
      </p>
    </form>
  </AppDialog>
</template>
