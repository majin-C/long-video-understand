package platform

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/apache/rocketmq-client-go/v2/consumer"
	"github.com/apache/rocketmq-client-go/v2/primitive"
	"github.com/bsm/redislock"
	"github.com/redis/go-redis/v9"
)

func TestConsumeAnalysisTaskWithoutModelSettingsInMessage(t *testing.T) {
	// 模拟提交端生成的消息。消费者应接收它，再由处理流程加载模型配置。
	body, err := json.Marshal(task{ID: "analysis-job", Kind: analysisTask, MediaID: 1, OwnerID: 1, Goal: defaultGoal})
	if err != nil {
		t.Fatal(err)
	}
	// 关闭 Redis 客户端，让任务处理在获取锁时确定性失败。返回重试表示消息通过了
	// 格式校验并进入处理流程。若消息被当作无效消息丢弃，消费者会直接确认成功。
	client := redis.NewClient(&redis.Options{})
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	app := &App{jobCtx: ctx, locks: redislock.New(client)}
	message := &primitive.MessageExt{Message: *primitive.NewMessage(taskTopic, body)}
	result, err := app.consume(ctx, message)
	if err != nil || result != consumer.ConsumeRetryLater {
		t.Fatalf("总结消息应进入处理流程，在 Redis 不可用时等待重试，实际结果为 %v，错误为 %v", result, err)
	}
}
