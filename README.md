# 长视频内容理解平台

平台支持本地视频分片续传、链接导入、音频下载和 ASR 转写。分析任务由 RocketMQ 调度，Go 后端调用 FFmpeg、Tesseract 和模型接口，生成带视频时间戳的结构化报告。

- 后端使用 Go 1.26、`net/http`、MySQL、Redis、RocketMQ 和 MinIO。
- 前端使用 Vue 3 和 Vite。
- ASR 和关键帧 OCR 按时间轴融合。长视频每 5 分钟建一个检索块，按关键词命中与向量余弦相似度选出最多 3 个相关块。
- Planner、Executor 与 Critic 使用同一批视频证据。Redis 保存视频上下文、检索索引和分析阶段状态，任务重试与同视频追问可复用。

## 本地启动

1. 安装 Go 1.26、Node.js、Docker 和 Compose。将 `ffmpeg`、`ffprobe`、`tesseract`、`yt-dlp` 加入 `PATH`，并安装 Tesseract 的 `chi_sim` 和 `eng` 语言数据。
2. 在根目录启动中间件。MinIO 从固定的官方源码发行版构建，首次启动需下载构建依赖。等 Broker 启动后创建分析 Topic。 [MinIO 官方发行版](https://github.com/minio/minio/releases/tag/RELEASE.2025-10-15T17-29-55Z)

   ```powershell
   docker compose up -d mysql redis minio rmqnamesrv rmqbroker
   docker compose exec -T rmqbroker sh mqadmin updateTopic -n rmqnamesrv:9876 -b 127.0.0.1:10911 -t video-agent-job
   ```

3. 在独立的 PowerShell 终端启动后端。Go 服务从工作目录读取 `server/.local-env.ps1` 中的模型配置，无需执行脚本。启动时会创建项目所需的数据库表和 MinIO 桶。

   ```powershell
   cd server
   go run .
   ```

4. 在另一个终端启动 Vue，打开 Vite 输出的地址，注册账号后上传视频并发起分析。

   ```powershell
   cd client
   npm ci
   npm run dev
   ```

## 模型设置

### 个人总结与平台模型

在「工作台 → 分析设置 → AI 总结模型」登录后可使用平台默认，或填写自己的 HTTPS API 根地址、模型名称和 Key。平台模式不需要个人 Key。更换个人服务的来源时必须填写新 Key。设置随账号保存在 MySQL，前端验证会话并通过同源 `/api` 代理调用后端。升级后重新登录，生产部署将 `/api` 同样转发至 Go 并移除路径前缀。

后端从 `server/.local-env.ps1` 读取平台总结、转写和向量服务。个人总结 API Key 按账号直接保存到 MySQL。设置界面只显示是否已保存。更新平台凭据之前先等待正在处理的任务完成。

| 用途 | 地址 | 名称 | 密钥 |
| --- | --- | --- | --- |
| 平台总结 | `AI_CHAT_BASE_URL` | `AI_CHAT_MODEL` | `AI_CHAT_API_KEY` |
| 平台转写 | `AI_ASR_BASE_URL` | `AI_ASR_MODEL` | `AI_ASR_API_KEY` |
| 平台向量 | `AI_EMBEDDING_BASE_URL` | `AI_EMBEDDING_MODEL` | `AI_EMBEDDING_API_KEY` |

转写使用百炼 Fun-ASR-Flash。北京地域的 API 根地址为 `https://<业务空间ID>.cn-beijing.maas.aliyuncs.com/api/v1`，型号为 `fun-asr-flash-2026-06-15`，密钥从同地域百炼控制台取得。仅平台管理员配置。纯文本模型无法用于句级转写，缺少有效时间戳的识别结果会失败。

### 文本剪辑

上线后导入新视频，从视频库或转写结果进入「文本剪辑」。点击「生成句级转写」会直接提交云端转写任务。识别完成后可定位句子、删句与撤销，也可通过「缩短长停顿」预览和排除候选区间。在预览画面中拖动字幕可以调整整条视频的字幕位置。位置会随草稿保存，并用于导出。导出任务由 RocketMQ 执行，完成后下载 MP4。

FFmpeg 需支持 silencedetect、libass、libx264 和 AAC。Windows 使用微软雅黑，Linux 准备 Noto Sans CJK SC。草稿、导出进度与私有视频只对登录账号开放，源文件保持原样。

## 其他环境变量

| 环境变量 | 默认值 |
| --- | --- |
| `APP_ADDR` | `127.0.0.1:9090` |
| `MYSQL_DSN` | `root:root@tcp(127.0.0.1:3307)/media_db` |
| `REDIS_URL` | `redis://127.0.0.1:6379/0` |
| `MINIO_URL` / `MINIO_BUCKET` | `http://127.0.0.1:9000` / `media` |
| `MINIO_ACCESS_KEY` / `MINIO_SECRET_KEY` | `minioadmin` / `minioadmin` |
| `ROCKETMQ_NAMESERVER` | `127.0.0.1:9876` |
| `VIDEO_DATA_DIR` | `data`（相对于后端启动目录） |
| `FFMPEG_PATH` / `FFPROBE_PATH` | `ffmpeg` / `ffprobe` |
| `TESSERACT_PATH` / `YTDLP_PATH` | `tesseract` / `yt-dlp` |

如需使用自定义路径，给对应命令设置可执行文件的绝对路径。旧版明文密码账号需要重新注册，旧版上传对象需要重新上传以便写入内容指纹。可以注册一个新的用户名进行验证。

## 接口与测试

Vue 通过 `/media` 接口管理视频，通过 `/debug/ai` 提交分析请求，并轮询 `/media/list` 获取结果。首次分析完成后，可通过 `POST /debug/follow-up?id=<视频ID>&question=<问题>` 发起基于该视频的追问。

链接导入和本地分片合并使用 `POST /media/upload-url` 和 `POST /media/complete-upload`。响应按行发送 JSON，只有收到 `complete` 才表示保存成功。下载视频流和音频流时分别统计字节数。来源没有报告总大小时，页面只显示已传输的数据量和处理阶段。

转写和总结的进度通过视频列表的 `textProgress`、`aiProgress` 返回。百分比表示当前步骤的完成比例，转写按音频段计，画面识别按关键帧计，索引按内容块计。模型推理期间显示当前阶段和轮次。关闭结果弹窗不会取消后台任务。

```powershell
cd server
go test ./...
go vet ./...
go build .
cd ../client
node --test src/api.test.js src/useVideos.test.js
npm run build
```

