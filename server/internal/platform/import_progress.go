package platform

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"video-agent-platform/server/internal/video"
)

// streamImport 沿原有 POST 连接逐行发送 JSON，前端可边下载边展示，无需再维护一组轮询任务。
// 发送首行之前仍然使用 HTTP 错误码。流开始后只有明确的 complete 事件才代表入库成功。
func streamImport(run func(http.ResponseWriter, *http.Request, video.Reporter) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		encoder := json.NewEncoder(w)
		controller := http.NewResponseController(w)
		var last time.Time
		var stage string
		report := func(p video.Progress) {
			// 本地磁盘合并可能每秒完成数百片。始终发送阶段切换与最后一个分片。
			if stage == p.Stage && p.Done != p.Total && time.Since(last) < 200*time.Millisecond {
				return
			}
			stage, last = p.Stage, time.Now()
			if encoder.Encode(p) == nil {
				_ = controller.Flush()
			}
		}
		if err := run(w, r, report); err != nil {
			if stage == "" {
				fail(w, err)
				return
			}
			slog.Error("视频导入失败", "stage", stage, "error", err)
			message := "视频下载失败，请检查链接是否可访问或需要登录"
			switch {
			case errors.Is(err, errInvalid):
				message = err.Error()
			case stage == "save":
				message = "保存视频失败，请检查存储服务后重试"
			case stage == "merge" || stage == "convert":
				message = "合并视频失败，请重试"
			}
			_ = encoder.Encode(map[string]string{"stage": "error", "message": message})
			return
		}
		report(video.Progress{Stage: "complete"})
	}
}
