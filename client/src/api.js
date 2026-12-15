import axios from 'axios'

// Go 后端对媒体列表和登录返回 JSON，对链接导入和分片合并返回逐行 JSON。
// 保留原生 Response，让音频下载、分片续传和业务错误使用各自的响应格式。
const apiBase = '/api'
let accountId
export const apiURL = path => apiBase + path
export function setRequestAccount(account) { accountId = account?.id }

// 账号编号只做一致性检查，权限以服务端会话为准。
function accountHeaders(path) {
  return accountId && !['/user/me', '/user/login', '/user/register'].includes(path)
    ? { 'X-FrameMind-Account': String(accountId) } : {}
}

export async function apiRequest(path, options = {}) {
  try {
    return await fetch(apiURL(path), { ...options, headers: { ...accountHeaders(path), ...options.headers } })
  } catch (error) {
    if (error.name === 'AbortError') throw error
    throw new Error('无法连接后端服务，请确认后端已启动且地址配置正确', { cause: error })
  }
}

// UI 使用统一的图标表达消息类型，移除接口文案开头自带的提示符。
export async function requireSuccess(response) {
  if (!response.ok) {
    const message = (await response.text()).replace(/^(❌|⚠️)\s*/, '')
    throw new Error(message || '操作失败，请稍后重试')
  }
  return response
}

// 浏览器的 fetch 无法逐次报告上传的字节数。仅分片发送使用项目已有的 Axios，
// 以 multipart 请求体的完成比例换算当前分片的净载荷，避免把表单头算进视频大小。
export async function uploadPart(body, onProgress) {
  try {
    await axios.post(apiURL('/media/upload-chunk'), body, {
      headers: accountHeaders('/media/upload-chunk'),
      onUploadProgress({ loaded, total, rate }) {
        if (total) onProgress(loaded / total, rate)
      }
    })
  } catch (error) {
    const message = error.response?.data
    throw new Error(typeof message === 'string' ? message.replace(/^(❌|⚠️)\s*/, '') : '上传中断，重新选择同一视频即可续传')
  }
}

// 网络分块可能切断汉字，也可能一次带回多条进度。按换行拆帧，只在服务端确认入库后报成功。
export async function readImportProgress(response, onProgress) {
  await requireSuccess(response)
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      const lines = (buffer + value).split('\n')
      buffer = lines.pop()
      for (const line of lines) {
        if (!line.trim()) continue
        const event = JSON.parse(line)
        if (event.stage === 'error') throw new Error(event.message)
        if (event.stage === 'complete') return
        onProgress(event)
      }
    }
  } catch (error) {
    if (!(error instanceof TypeError || error instanceof SyntaxError)) throw error
  } finally {
    reader.releaseLock()
  }
  throw new Error('导入连接中断，请先在视频库确认结果再重试')
}
