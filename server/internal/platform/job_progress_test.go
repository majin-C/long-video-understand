package platform

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"video-agent-platform/server/internal/video"
)

func TestConcurrentJobProgress(t *testing.T) {
	// 仅在显式提供测试 Redis 时执行。选择负数视频 ID 与真实的自增主键隔离，
	// 用独立随机任务 ID 验证列表批量读取，绝不写入 MySQL 或消息队列。
	address := os.Getenv("TEST_REDIS_URL")
	if address == "" {
		t.Skip("未指定 TEST_REDIS_URL")
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{redis: redis.NewClient(options)}
	t.Cleanup(func() { app.redis.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	id := -time.Now().UnixNano()
	start := func(kind string) video.Reporter {
		job := task{MediaID: id, Kind: kind, ID: randomID()}
		if ok, err := app.redis.SetNX(ctx, job.pendingKey(), job.ID, time.Minute).Result(); err != nil || !ok {
			t.Fatalf("无法创建隔离测试任务: %v", err)
		}
		// 清理只涉及本次生成的键，并在关闭测试连接前执行。
		t.Cleanup(func() {
			compareDelete.Run(ctx, app.redis, []string{job.pendingKey()}, job.ID)
			app.redis.Del(ctx, "video:progress:"+job.ID)
		})
		return app.jobReporter(ctx, job)
	}
	text, ai := start(transcribeTask), start(analysisTask)
	text.Step("asr", 2, 4)
	ai.Step("asr", 1, 4)
	ai.Step("ocr", 4, 4)
	empty, pending := "", pendingSummary
	files := []MediaFile{{ID: id, Transcript: &empty, Summary: &pending}}
	app.attachProgress(ctx, files)
	if steps := files[0].TextProgress; len(steps) != 1 || steps[0].Done != 2 {
		t.Fatalf("独立转写进度异常: %+v", steps)
	}
	if steps := files[0].AIProgress; len(steps) != 2 || steps[0].Done != 1 || steps[1].Stage != "ocr" {
		t.Fatalf("并行分支进度异常: %+v", steps)
	}
	// 切换到生成阶段时不应继续展示旧的语音和画面进度。已完成的独立转写也不再附加进度。
	ai.Step("generate", 1, 0)
	done := "转写完成"
	files = []MediaFile{{ID: id, Transcript: &done, Summary: &pending}}
	app.attachProgress(ctx, files)
	if steps := files[0].AIProgress; len(steps) != 1 || steps[0].Stage != "generate" || len(files[0].TextProgress) != 0 {
		t.Fatalf("阶段切换异常: %+v", files[0])
	}
}
