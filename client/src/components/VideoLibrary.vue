<script setup>
import { computed, ref } from 'vue'
import {
  ChevronRight, Download, FileText, FileVideo, Film, LoaderCircle,
  Search, Sparkles, Trash2, UserRound
} from '@lucide/vue'
import TaskProgress from './TaskProgress.vue'

const props = defineProps({
  page: { type: String, required: true },
  videos: { type: Array, required: true },
  signedIn: Boolean,
  loading: Boolean,
  listError: String,
  downloading: Number
})
const emit = defineEmits(['edit', 'login', 'view', 'remove', 'download', 'reload'])
const search = ref('')
const workbench = computed(() => props.page === 'home')
const visibleVideos = computed(() => {
  // 接口按上传时间倒序返回。首页只取最新的五条，完整列表允许按文件名搜索。
  if (workbench.value) return props.videos.slice(0, 5)
  const query = search.value.trim().toLocaleLowerCase()
  return props.videos.filter(item => item.filename.toLocaleLowerCase().includes(query))
})

const headings = { home: '最近视频', library: '全部视频', text: '转写记录', ai: '总结记录' }
const actionNames = {
  text: { idle: '提取文字', pending: '转写中', done: '查看转写', failed: '重新转写' },
  ai: { idle: 'AI 总结', pending: '总结中', done: '查看总结', failed: '重新总结' }
}
const actions = computed(() => {
  if (props.page === 'text' || props.page === 'ai') return [props.page]
  return ['text', 'ai']
})

const dateFormatter = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false
})
</script>

<template>
  <section class="panel library-panel" :class="{ 'full-library': !workbench }" aria-labelledby="library-title">
    <div class="panel-heading">
      <h2 id="library-title">{{ headings[page] }}</h2>
      <a v-if="workbench" href="#library" class="text-button all-videos">查看全部 <ChevronRight :size="17" /></a>
      <label v-else-if="signedIn && videos.length" class="field-with-icon search-field">
        <Search :size="17" />
        <input v-model="search" type="search" placeholder="搜索视频名称" aria-label="搜索视频名称" />
      </label>
    </div>

    <div v-if="loading && !videos.length" class="empty-state" role="status">
      <LoaderCircle :size="28" class="spin" />正在加载视频…
    </div>
    <div v-else-if="listError && !videos.length" class="empty-state">
      <p>{{ listError }}</p>
      <button class="text-button" @click="emit('reload')">重新加载</button>
    </div>
    <div v-else-if="!visibleVideos.length" class="empty-state">
      <!-- 空列表也保留当前功能入口，访客可以直接登录，空账号可返回工作台添加视频。 -->
      <span class="empty-art" aria-hidden="true">
        <span class="empty-card"></span>
        <span class="empty-screen"><Film :size="31" :stroke-width="1.65" /></span>
      </span>
      <template v-if="!signedIn">
        <p>登录后查看{{ workbench ? '最近视频' : headings[page] }}</p>
        <button class="outline login-empty" @click="emit('login')"><UserRound :size="16" />登录 / 注册</button>
      </template>
      <template v-else-if="search.trim()">
        <p>没有找到匹配的视频</p>
        <button class="text-button" @click="search = ''">清空搜索</button>
      </template>
      <template v-else>
        <p>暂无视频</p>
        <a v-if="!workbench" class="text-button" href="#home">前往工作台导入视频</a>
        <span v-else class="hint">导入的视频会显示在这里</span>
      </template>
    </div>

    <ul v-else class="video-list">
      <li v-for="item in visibleVideos" :key="item.id" class="video-row">
        <div class="file-icon"><FileVideo :size="23" /></div>
        <div class="video-info">
          <h3 class="truncate" :title="item.filename">{{ item.filename }}</h3>
          <time v-if="item.uploadTime" :datetime="item.uploadTime">{{ dateFormatter.format(new Date(item.uploadTime)) }}</time>
        </div>
        <div class="video-actions">
          <button v-for="kind in actions" :key="kind"
            class="video-action" :class="{ 'failed-action': item[kind] === 'failed' }"
            :disabled="item.status !== 'COMPLETED'" @click="emit('view', item, kind)">
            <component :is="kind === 'ai' ? Sparkles : FileText" :size="17" />
            {{ actionNames[kind][item[kind]] }}
          </button>
          <template v-if="page === 'library' || workbench">
            <button class="video-action" :disabled="item.status !== 'COMPLETED'" @click="emit('edit', item)">文本剪辑</button>
            <button class="icon-button" :disabled="downloading != null" title="下载音频" aria-label="下载音频"
              @click="emit('download', item)">
              <LoaderCircle v-if="downloading === item.id" class="spin" :size="18" />
              <Download v-else :size="18" />
            </button>
            <button class="icon-button danger" title="删除视频" aria-label="删除视频" @click="emit('remove', item)">
              <Trash2 :size="18" />
            </button>
          </template>
        </div>
        <!-- 作业分开显示，避免并发任务覆盖彼此的进度。点击操作按钮仍可打开详细弹窗。 -->
        <template v-for="kind in actions" :key="kind">
          <div v-if="item[kind] === 'pending'" class="row-progress">
            <span>{{ kind === 'ai' ? 'AI 总结' : '文字转写' }}</span>
            <TaskProgress :kind="kind" :steps="item[kind + 'Progress']" compact />
          </div>
        </template>
      </li>
    </ul>
  </section>
</template>
