package platform

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"video-agent-platform/server/internal/video"
)

const pendingSummary = "任务已进入消息队列，正在等待处理"

// 每次提交使用独立任务 ID。重试时重新上报当前阶段，旧任务的进度不会串入新任务。
// 快照由 Redis 短期保存，最终结果依旧以数据库为准。进度写入失败不应导致模型被重复调用。
func (a *App) jobReporter(ctx context.Context, job task) video.Reporter {
	var mu sync.Mutex
	var audio, frames video.Progress
	var last time.Time
	return func(p video.Progress) {
		mu.Lock()
		defer mu.Unlock()
		steps := []video.Progress{p}
		// 两条并行分支的总量、单位都不同，各自保留最近一次的结果，按固定顺序展示。
		if p.Stage == "asr" || p.Stage == "ocr" {
			branch := &audio
			if p.Stage == "ocr" {
				branch = &frames
			}
			*branch = p
			if audio.Stage != "" && frames.Stage != "" {
				steps = []video.Progress{audio, frames}
			}
		}
		// OCR 可能在一次页面轮询内识别大量关键帧，保留起点、终点和中间快照即可。
		if p.Done > 0 && p.Done < p.Total && time.Since(last) < 300*time.Millisecond {
			return
		}
		last = time.Now()
		if err := setJSON(ctx, a.redis, "video:progress:"+job.ID, steps, jobTimeout); err != nil {
			slog.Warn("记录任务进度失败", "job", job.ID, "error", err)
		}
	}
}

// attachProgress 只读取仍在排队或处理的项目，批量解析任务归属和快照，避免每个视频各发一次请求。
// 消费者可能运行在不同进程中。数据库已完成的结果始终优先，不会被稍晚过期的快照覆盖。
func (a *App) attachProgress(ctx context.Context, items []MediaFile) {
	var keys []string
	var targets []*[]video.Progress
	for i := range items {
		file := &items[i]
		if file.Transcript != nil && *file.Transcript == "" {
			keys = append(keys, task{MediaID: file.ID, Kind: transcribeTask}.pendingKey())
			targets = append(targets, &file.TextProgress)
		}
		if file.Summary != nil && *file.Summary == pendingSummary {
			keys = append(keys, task{MediaID: file.ID, Kind: analysisTask}.pendingKey())
			targets = append(targets, &file.AIProgress)
		}
	}
	if len(keys) == 0 {
		return
	}
	owners, err := a.redis.MGet(ctx, keys...).Result()
	if err != nil {
		slog.Warn("读取任务归属失败", "error", err)
		return
	}
	var snapshots []string
	var active []*[]video.Progress
	for i, value := range owners {
		if id, ok := value.(string); ok {
			snapshots = append(snapshots, "video:progress:"+id)
			active = append(active, targets[i])
		}
	}
	if len(snapshots) == 0 {
		return
	}
	values, err := a.redis.MGet(ctx, snapshots...).Result()
	if err != nil {
		slog.Warn("读取任务进度失败", "error", err)
		return
	}
	for i, value := range values {
		if data, ok := value.(string); ok {
			if err := json.Unmarshal([]byte(data), active[i]); err != nil {
				slog.Warn("解析任务进度失败", "error", err)
			}
		}
	}
}
