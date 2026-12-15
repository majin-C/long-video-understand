<script setup>
import { ref } from 'vue'
import { Link2, Play, Upload } from '@lucide/vue'
import { apiRequest, readImportProgress, requireSuccess, uploadPart } from '../api.js'
import TaskProgress from './TaskProgress.vue'

const props = defineProps({ user: Object })
const emit = defineEmits(['login', 'imported', 'error', 'busy'])
const input = ref(null)
const url = ref('')
const dragging = ref(false)
const source = ref('')
const progress = ref(null)
const activeName = ref('')

// 与服务端的分片限制一致。续传记录关联当前账号，避免同一浏览器切换账号时串用上传会话。
const chunkSize = 5 * 1024 * 1024

async function uploadLocal(file) {
  const totalChunks = Math.ceil(file.size / chunkSize)
  const storageKey = ['upload', props.user.id, file.name, file.size, file.lastModified].join(':')
  let uploadId = localStorage.getItem(storageKey)
  let received = new Set()

  if (uploadId) {
    const state = await apiRequest('/media/upload-status?' + new URLSearchParams({ uploadId }))
    // 会话过期才新建。临时网络故障时保留本地标识，方便下次继续。
    if (state.status === 404) {
      localStorage.removeItem(storageKey)
      uploadId = null
    } else {
      await requireSuccess(state)
      received = new Set(await state.json())
    }
  }

  if (!uploadId) {
    const query = new URLSearchParams({ filename: file.name, totalChunks })
    const init = await apiRequest('/media/init-upload?' + query, { method: 'POST' })
    await requireSuccess(init)
    uploadId = await init.text()
    localStorage.setItem(storageKey, uploadId)
  }

  // 续传允许已有分片不连续。用每一片的实际字节长度累计，最后一片通常不足 5 MiB。
  let confirmed = 0
  for (const i of received) confirmed += Math.min(chunkSize, file.size - i * chunkSize)
  progress.value = { stage: 'upload', done: confirmed, total: file.size }
  for (let index = 0; index < totalChunks; index++) {
    if (received.has(index)) continue
    const body = new FormData()
    body.append('uploadId', uploadId)
    body.append('chunkIndex', String(index))
    body.append('totalChunks', String(totalChunks))
    const part = file.slice(index * chunkSize, (index + 1) * chunkSize)
    body.append('file', part)
    await uploadPart(body, (fraction, speed) => {
      progress.value = { stage: 'upload', done: confirmed + Math.floor(part.size * fraction), total: file.size, speed }
    })
    confirmed += part.size
  }

  progress.value = { stage: 'merge', done: 0, total: totalChunks }
  const query = new URLSearchParams({ uploadId })
  await streamImport('/media/complete-upload?' + query)
  localStorage.removeItem(storageKey)
}

// 合并与链接下载均由服务器执行。请求保持到最终入库，期间可以在站内切换页面。
async function streamImport(path, body) {
  const response = await apiRequest(path, { method: 'POST', body })
  await readImportProgress(response, update => { progress.value = update })
}

async function importLink() {
  const body = new FormData()
  body.append('url', url.value.trim())
  await streamImport('/media/upload-url', body)
  url.value = ''
}

// 三种入口共用同一个忙碌状态，避免链接导入与本地上传相互覆盖进度。
async function startImport(file) {
  dragging.value = false
  if (progress.value) return
  if (!props.user) {
    emit('login')
    return
  }
  if (file) {
    if (!file.size || (!file.type.startsWith('video/') && !/\.(mp4|mkv|mov|avi|webm|m4v|flv)$/i.test(file.name))) {
      emit('error', '请选择有效的视频文件')
      return
    }
  } else if (!/^https?:\/\/\S+$/i.test(url.value.trim())) {
    emit('error', '请粘贴有效的 HTTP 或 HTTPS 视频链接')
    return
  }

  source.value = file ? 'local' : 'link'
  // 地址可能包含冗长的跟踪参数，进度区只显示站点和路径，输入框保留完整链接。
  activeName.value = file ? file.name : url.value.trim().split(/[?#]/)[0]
  progress.value = file ? { stage: 'upload', done: 0, total: file.size } : { stage: 'resolve' }
  emit('busy', true)
  try {
    if (file) await uploadLocal(file)
    else await importLink()
    emit('imported')
  } catch (error) {
    emit('error', error.message)
  } finally {
    progress.value = null
    emit('busy', false)
  }
}

function chooseFile() {
  if (props.user) input.value.click()
  else emit('login')
}

function selected(event) {
  const file = event.target.files[0]
  // 清空原生输入值，上传失败后再次选择同一文件也能触发 change。
  event.target.value = ''
  if (file) startImport(file)
}

function dropped(event) {
  dragging.value = false
  const file = event.dataTransfer.files[0]
  if (file) startImport(file)
}
</script>

<template>
  <section class="panel import-panel" aria-labelledby="import-title">
    <h2 id="import-title">导入视频</h2>
    <input ref="input" type="file" accept="video/*,.mkv,.flv,.avi" hidden @change="selected" />
    <button v-if="!progress"
      class="dropzone" :class="{ dragging }"
      @click="chooseFile" @dragover.prevent="dragging = true"
      @dragleave.prevent="dragging = false" @drop.prevent="dropped"
    >
      <!-- 用文件夹与播放符号标识本地视频入口，点击、键盘和拖放的目标一致。 -->
      <span class="folder-art" aria-hidden="true">
        <span class="folder-tab"></span>
        <span class="folder-sheet"></span>
        <span class="folder-cover"><Play :size="22" stroke-width="0" fill="currentColor" /></span>
        <span class="upload-bubble"><Upload :size="14" :stroke-width="2.6" /></span>
      </span>
      <span v-if="dragging" class="drop-title">松开鼠标上传视频</span>
      <span v-else class="drop-title"><strong>点击上传</strong> 或将视频拖到此处</span>
      <span class="hint">支持 MP4、MOV、AVI、MKV 等格式</span>
    </button>
    <!-- 工作中的进度区是独立的状态区域，避免被禁用按钮的无障碍语义隐藏。 -->
    <div v-else class="dropzone import-status" @dragover.prevent @drop.prevent>
      <TaskProgress :kind="source" :steps="[progress]" />
      <span class="hint truncate" :title="activeName">{{ activeName }}</span>
    </div>
    <form class="link-line" @submit.prevent="startImport()">
      <label class="field-with-icon">
        <Link2 :size="19" />
        <input v-model="url" :disabled="!!progress" aria-label="视频链接" placeholder="粘贴视频链接" inputmode="url" />
      </label>
      <button class="primary import-link" :disabled="!!progress">导入</button>
    </form>
  </section>
</template>
