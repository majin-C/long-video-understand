<script setup>
import { Bell, Clock3, PanelRightOpen, RotateCcw, Sparkles } from '@lucide/vue'
import ModelSettings from './ModelSettings.vue'

const settings = defineModel({ required: true })
defineProps({ user: Object })
const emit = defineEmits(['reset', 'models-saved', 'login'])

// 这些开关只影响工作台的呈现和通知。用户在视频列表中主动发起分析时才会调用模型。
const switches = [
  { key: 'timestamps', label: '显示时间戳', detail: '在 AI 总结中显示证据对应的视频时间', icon: Clock3 },
  { key: 'autoOpen', label: '自动打开结果', detail: '后台任务完成后打开对应结果', icon: PanelRightOpen },
  { key: 'notify', label: '完成提醒', detail: '转写或总结完成时在页面内提示', icon: Bell }
]
</script>

<template>
  <section class="panel settings-panel" aria-labelledby="settings-title">
    <div class="panel-heading">
      <h2 id="settings-title">分析设置</h2>
      <button class="icon-button reset" title="重置工作台偏好（不含模型设置）" aria-label="重置工作台偏好" @click="emit('reset')">
        <RotateCcw :size="18" />
      </button>
    </div>
    <div class="setting-rows">
      <div class="setting-row mode-row">
        <div class="setting-name"><Sparkles />总结模式</div>
        <div class="segment-control" role="group" aria-label="总结模式">
          <button v-for="mode in ['通用', '课程', '会议']" :key="mode" :aria-pressed="settings.mode === mode"
            @click="settings.mode = mode">{{ mode }}</button>
        </div>
      </div>
      <!-- 总结模式只影响当前浏览器。个人模型设置随账号保存，不跟随工作台的重置按钮。 -->
      <ModelSettings :user="user" @login="emit('login')" @saved="emit('models-saved')" />
      <button v-for="item in switches" :key="item.key" role="switch" class="setting-row"
        :aria-label="item.label" :aria-checked="settings[item.key]" :title="item.detail"
        @click="settings[item.key] = !settings[item.key]">
        <span class="setting-name"><component :is="item.icon" />{{ item.label }}</span>
        <span class="switch" aria-hidden="true"></span>
      </button>
    </div>
  </section>
</template>
