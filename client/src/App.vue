<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  CheckCircle2, CircleAlert, CircleHelp, CircleUserRound,
  Copy, FileText, FolderOpen, LayoutDashboard, LogOut, Menu,
  RefreshCw, Sparkles, X
} from '@lucide/vue'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import { apiRequest, requireSuccess, setRequestAccount } from './api.js'
import { useVideos } from './useVideos.js'
import AppDialog from './components/AppDialog.vue'
import AuthDialog from './components/AuthDialog.vue'
import VideoImport from './components/VideoImport.vue'
import ProcessingSettings from './components/ProcessingSettings.vue'
import VideoLibrary from './components/VideoLibrary.vue'
import TaskProgress from './components/TaskProgress.vue'
import VideoEditor from './components/VideoEditor.vue'
const editingVideo = ref(null)

// 四个视图共享账号、视频和处理进度。使用页面锚点支持浏览器前进、后退和刷新。
const pages = [
  { id: 'home', label: '工作台', icon: LayoutDashboard },
  { id: 'library', label: '视频库', icon: FolderOpen },
  { id: 'text', label: '文字转写', icon: FileText },
  { id: 'ai', label: 'AI 总结', icon: Sparkles }
]
const page = ref(pages[0])
const navOpen = ref(false)
const authOpen = ref(false)
const helpOpen = ref(false)
const deleting = ref(null)
const removing = ref(false)
const deleteError = ref('')
const uploading = ref(false)
const toast = ref(null)
const connected = ref(null)
const refreshing = ref(false)
let messageTimer
let healthTimer

function readLocal(key) {
  try {
    return JSON.parse(localStorage.getItem(key))
  } catch {
    // 被中断的写入可能留下无效内容，清除对应的本地条目供下次保存。
    localStorage.removeItem(key)
    return null
  }
}
const user = ref(null)
// 浏览器只持久化工作台偏好。模型地址、名称和凭据均由独立的设置表单交给后端管理。
const defaults = { mode: '通用', timestamps: true, autoOpen: false, notify: true }
const savedSettings = readLocal('video-settings') || {}
const settings = ref(Object.fromEntries(Object.entries(defaults).map(([key, value]) => [key, savedSettings[key] ?? value])))
watch(settings, value => localStorage.setItem('video-settings', JSON.stringify(value)), { deep: true })

function notify(message, error = false) {
  clearTimeout(messageTimer)
  toast.value = { message, error }
  messageTimer = setTimeout(() => { toast.value = null }, 4000)
}

const {
  videos, loading, listError, result, resultVideo, downloading,
  refreshVideos, viewResult, removeVideo, downloadAudio
} = useVideos(user, settings, notify)

function navigate() {
  page.value = pages.find(item => item.id === location.hash.slice(1)) || pages[0]
  // 切换页面时只更新功能名称，品牌与首屏标题保持一致。
  document.title = page.value.label + ' · FrameMind'
  navOpen.value = false
  window.scrollTo(0, 0)
}

function signIn(account) {
  setRequestAccount(account)
  user.value = account
  authOpen.value = false
  notify('欢迎回来，' + account.nickname)
}

async function refreshAccount() {
  try {
    const response = await apiRequest('/user/me')
    const account = response.ok ? await response.json() : null
    if (user.value?.id !== account?.id) {
      setRequestAccount(account)
      user.value = account
      deleting.value = null
      editingVideo.value = null
    }
  } catch {
    // 临时断网不应丢弃用户正在编辑的内容。
  }
}

async function signOut() {
  try {
    const response = await apiRequest('/user/logout', { method: 'POST' })
    if (response.status !== 401) await requireSuccess(response)
    await refreshAccount()
    notify('已退出登录')
  } catch (error) { notify(error.message, true) }
}

function imported() {
  notify('视频已导入')
  refreshVideos()
}

async function confirmDelete() {
  removing.value = true
  try {
    await removeVideo(deleting.value)
    deleting.value = null
  } catch (error) {
    deleteError.value = error.message
  } finally {
    removing.value = false
  }
}

// 按真实健康检查更新状态。列表接口只在登录时调用，访客也能看到服务是否在线。
async function checkHealth() {
  try {
    const response = await apiRequest('/health', { signal: AbortSignal.timeout(5000) })
    connected.value = response.ok && (await response.text()).trim() === 'ok'
  } catch {
    connected.value = false
  }
}

async function refresh() {
  if (refreshing.value) return
  refreshing.value = true
  await Promise.all([checkHealth(), refreshVideos()])
  refreshing.value = false
  if (!connected.value) notify('后端服务未连接，请稍后重试', true)
  else if (!listError.value) notify('已刷新')
}

const reportText = computed(() => {
  if (!resultVideo.value) return ''
  if (result.value.kind === 'text') return resultVideo.value.transcriptText || ''
  const report = (resultVideo.value.aiSummary || '').replace(/<think>[\s\S]*?<\/think>/gi, '').trim()
  // 时间戳开关只改变当前呈现，库里的原始证据始终保留。
  return settings.value.timestamps ? report : report.replace(/^- \[\d+:\d{2}\] /gm, '- ')
})
const reportHTML = computed(() => DOMPurify.sanitize(marked.parse(reportText.value)))

async function copyResult() {
  try {
    await navigator.clipboard.writeText(reportText.value)
    notify('结果已复制')
  } catch {
    notify('复制失败，请选中文本手动复制', true)
  }
}

onMounted(() => {
  refreshAccount()
  window.addEventListener('focus', refreshAccount)
  navigate()
  window.addEventListener('hashchange', navigate)
  checkHealth()
  healthTimer = setInterval(checkHealth, 30000)
})
onBeforeUnmount(() => {
  window.removeEventListener('focus', refreshAccount)
  clearInterval(healthTimer)
  clearTimeout(messageTimer)
  window.removeEventListener('hashchange', navigate)
})
</script>

<template>
  <div class="app-shell" @keydown.esc="navOpen = false">
    <button v-if="navOpen" aria-label="关闭导航" class="nav-backdrop" @click="navOpen = false"></button>
    <aside id="navigation" class="rail" :class="{ expanded: navOpen }">
      <a class="brand" href="#home" aria-label="FrameMind 工作台" @click="navOpen = false">
        <!-- 原创场记板标记与侧栏图标共用黑色，在选中项上使用浅蓝色背景。 -->
        <span class="brand-mark" aria-hidden="true"><i></i></span>
        FrameMind
      </a>
      <nav aria-label="主导航">
        <a v-for="entry in pages" :key="entry.id" :href="'#' + entry.id"
          :aria-current="page.id === entry.id ? 'page' : undefined" @click="navOpen = false">
          <component :is="entry.icon" :size="22" :stroke-width="2.1" />{{ entry.label }}
        </a>
      </nav>
      <div class="rail-footer">
        <div class="connection" role="status">
          <span class="status-light" :class="{ online: connected, offline: connected === false }"></span>
          {{ connected == null ? '连接中' : connected ? '服务已连接' : '服务未连接' }}
        </div>
        <button class="icon-button" :disabled="refreshing" aria-label="刷新服务状态和视频列表" title="刷新"
          @click="refresh"><RefreshCw :size="17" :class="{ spin: refreshing }" /></button>
      </div>
    </aside>

    <div class="workspace">
      <header class="topbar">
        <button class="icon-button menu-toggle" aria-label="打开导航" aria-controls="navigation" :aria-expanded="navOpen"
          @click="navOpen = true"><Menu /></button>
        <h1>{{ page.label }}</h1>
        <div class="top-actions">
          <a v-if="uploading && page.id !== 'home'" class="in-progress text-button" href="#home">查看导入进度</a>
          <button class="icon-button" aria-label="使用帮助" title="使用帮助" @click="helpOpen = true">
            <CircleHelp :size="22" />
          </button>
          <span class="divider"></span>
          <button v-if="!user" class="account" @click="authOpen = true">
            <CircleUserRound :size="23" />登录 / 注册
          </button>
          <template v-else>
            <span class="account"><CircleUserRound :size="23" /><span class="truncate">{{ user.nickname }}</span></span>
            <button class="icon-button" aria-label="退出登录" :title="uploading ? '请等待视频导入完成' : '退出登录'"
              :disabled="uploading" @click="signOut"><LogOut :size="19" /></button>
          </template>
        </div>
      </header>
      <main>
        <!-- 导入期间仅隐藏工作台，切换到其他视图时保留文件输入、链接和上传进度。 -->
        <div v-show="page.id === 'home'" class="dashboard">
          <VideoImport :user="user" @login="authOpen = true" @imported="imported" @busy="uploading = $event"
            @error="notify($event, true)" />
          <ProcessingSettings :key="user?.id || 0" :user="user" @login="authOpen = true" v-model="settings" @reset="settings = { ...defaults }; notify('已恢复本机偏好，模型设置保持不变')"
            @models-saved="notify('已保存个人总结设置')" />
        </div>
        <VideoLibrary :key="page.id" :page="page.id" :videos="videos" :loading="loading" :list-error="listError"
          :signed-in="!!user" :downloading="downloading" @login="authOpen = true" @view="viewResult"
          @edit="editingVideo = $event" @reload="refreshVideos" @download="downloadAudio" @remove="deleteError = ''; deleting = $event" />
      </main>
    </div>

    <VideoEditor v-if="editingVideo && user" :item="editingVideo" @close="editingVideo = null; refreshVideos()" />
    <AuthDialog v-if="authOpen" @close="authOpen = false" @signed-in="signIn" />

    <AppDialog v-if="helpOpen" title="使用帮助" @close="helpOpen = false">
      <div class="help-content">
        <h3>导入视频</h3>
        <p>登录后选择或拖入本地视频，也可以粘贴视频链接。上传中断时，重新选择同一个文件即可续传。</p>
        <h3>转写与总结</h3>
        <p>在视频库选择「提取文字」或「AI 总结」。总结模式用于新任务，可以按通用、课程或会议场景生成报告。</p>
        <h3>文本剪辑与字幕</h3>
        <p>从视频库进入文本剪辑，生成句级转写后选择要删除的句子。打开停顿压缩后可逐项取消建议。预览后保存草稿，导出并下载带字幕的 MP4。</p>
        <h3>查看结果</h3>
        <p>任务在后台处理。你可以随时回到「文字转写」或「AI 总结」查看进度和结果，或在视频库下载 MP3 音频。</p>
      </div>
    </AppDialog>

    <AppDialog v-if="deleting" title="删除视频" @close="!removing && (deleting = null)">
      <p class="delete-copy">确认删除“{{ deleting.filename }}”及其转写、总结、剪辑草稿和成片吗？删除后无法恢复。</p>
      <p v-if="deleteError" class="error-text" role="alert">{{ deleteError }}</p>
      <div class="dialog-actions">
        <button class="outline" :disabled="removing" @click="deleting = null">取消</button>
        <button class="primary delete-confirm" :disabled="removing" @click="confirmDelete">删除</button>
      </div>
    </AppDialog>

    <AppDialog v-if="resultVideo" wide :title="result.kind === 'ai' ? 'AI 总结' : '文字转写'" @close="result = null">
      <div class="report-tools">
        <span class="truncate" :title="resultVideo.filename">{{ resultVideo.filename }}</span>
        <button v-if="result.kind === 'text'" class="text-button" @click="editingVideo = resultVideo; result = null">文本剪辑</button>
        <button v-if="resultVideo[result.kind] === 'done'" class="text-button" @click="copyResult">
          <Copy :size="16" />复制
        </button>
      </div>
      <div v-if="resultVideo[result.kind] === 'pending'" class="result-state" role="status">
        <!-- 弹窗与列表读取同一份任务快照，关闭弹窗不会中断轮询。 -->
        <TaskProgress :kind="result.kind" :steps="resultVideo[result.kind + 'Progress']" />
        <p v-if="listError" class="error-text">进度更新失败，正在重新连接…</p>
        <p v-else>可以关闭窗口，稍后在列表中查看结果。</p>
      </div>
      <div v-else-if="resultVideo[result.kind] === 'failed'" class="result-state">
        <CircleAlert class="error-text" :size="30" />
        <p>{{ reportText }}</p>
        <button class="outline" @click="viewResult(resultVideo, result.kind)">重试</button>
      </div>
      <article v-else-if="result.kind === 'ai'" class="report" v-html="reportHTML"></article>
      <article v-else class="report transcript">{{ reportText }}</article>
      <p v-if="toast && resultVideo[result.kind] === 'done'" role="status" class="copy-status">{{ toast.message }}</p>
    </AppDialog>

    <Transition name="toast">
      <div v-if="toast && !resultVideo" class="toast" :class="{ warning: toast.error }" role="status">
        <component :is="toast.error ? CircleAlert : CheckCircle2" :size="19" />
        <span>{{ toast.message }}</span>
        <button class="icon-button" aria-label="关闭通知" @click="toast = null"><X :size="16" /></button>
      </div>
    </Transition>
  </div>
</template>
