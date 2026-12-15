package platform

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apache/rocketmq-client-go/v2"
	"github.com/apache/rocketmq-client-go/v2/consumer"
	"github.com/apache/rocketmq-client-go/v2/primitive"
	"github.com/apache/rocketmq-client-go/v2/producer"
	"github.com/go-redis/redis_rate/v10"
	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"

	"video-agent-platform/server/internal/video"
)

const (
	taskTopic      = "video-agent-job"
	analysisTask   = "analysis"
	transcribeTask = "transcription"
	defaultGoal    = "理解视频核心内容并生成结构化分析报告"
	jobTimeout     = 90 * time.Minute
	checkpointTTL  = 7 * 24 * time.Hour
)

type task struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	MediaID int64  `json:"mediaId"`
	Goal    string `json:"goal"`
	// 队列绑定所有者，模型配置从服务端或任务快照读取。
	OwnerID    int64        `json:"ownerId"`
	CustomChat bool         `json:"customChat,omitempty"`
	Confirm    bool         `json:"-"`
	Models     video.Models `json:"-"`
}

func (job task) pendingKey() string {
	return fmt.Sprintf("video:pending:%d:%s", job.MediaID, job.Kind)
}

// 不同服务可能提供同名模型。缓存按每项能力的地址和名称隔离，绝不把密钥放进缓存键。
func modelCacheKey(model video.Model) string {
	return base64.RawURLEncoding.EncodeToString([]byte(model.BaseURL)) + ":" +
		base64.RawURLEncoding.EncodeToString([]byte(model.Name))
}

// 语音与画面证据只依赖转写服务，单独更换总结或向量服务时仍可复用。
func (job task) segmentsKey(fingerprint string) string {
	return fmt.Sprintf("video:segments:%d:", job.OwnerID) + fingerprint + ":" + modelCacheKey(job.Models.ASR)
}

// 内容块的摘要由对话模型生成，向量由嵌入模型生成，二者变化都需要使用不同的索引。
func (job task) indexKey(fingerprint string) string {
	return "video:index:" + job.segmentsKey(fingerprint) + ":" + modelCacheKey(job.Models.Chat) + ":" + modelCacheKey(job.Models.Embedding)
}

func (job task) checkpointKey(fingerprint string) string {
	// 检查点同时绑定视频、模型组合和分析目标，避免直接返回其他模型的报告。
	return fmt.Sprintf("video:agent:%d:%s:%s", job.MediaID, job.indexKey(fingerprint),
		base64.RawURLEncoding.EncodeToString([]byte(job.Goal)))
}

func (a *App) openQueue() error {
	nameservers := primitive.NamesrvAddr(strings.Split(a.config.RocketMQ, ","))
	p, err := rocketmq.NewProducer(producer.WithNameServer(nameservers), producer.WithGroupName("video-agent-producer"))
	if err != nil {
		return err
	}
	a.producer = p
	if err := p.Start(); err != nil {
		return err
	}
	c, err := rocketmq.NewPushConsumer(consumer.WithNameServer(nameservers),
		consumer.WithGroupName("video-agent-worker"), consumer.WithConsumeGoroutineNums(4),
		consumer.WithConsumeFromWhere(consumer.ConsumeFromFirstOffset), consumer.WithConsumeMessageBatchMaxSize(1),
		consumer.WithMaxReconsumeTimes(15), consumer.WithConsumeTimeout(jobTimeout+time.Minute))
	if err != nil {
		return err
	}
	a.consumer = c
	if err := c.Subscribe(taskTopic, consumer.MessageSelector{}, a.consume); err != nil {
		return err
	}
	return c.Start()
}

// compareDelete 只清理自己写入的待执行记录，迟到的消息不会清掉新任务。
var compareDelete = redis.NewScript(`
if redis.call("GET",KEYS[1]) == ARGV[1] then
    return redis.call("DEL",KEYS[1])
end
return 0`)

func (a *App) submit(ctx context.Context, job task) error {
	if _, err := a.ownFile(ctx, job.MediaID); err != nil {
		return err
	}
	job.OwnerID = accountID(ctx)
	ai := a.currentAI()
	if job.Kind == analysisTask {
		model, custom, err := a.personalChat(ctx, job.OwnerID)
		if err != nil {
			return err
		}
		ai.Chat, job.CustomChat = model, custom
	}
	// 单独转写无需配置聊天和向量密钥。总结任务还会执行索引和推理。
	_, timelineErr := a.getTimeline(ctx, job.MediaID)
	if timelineErr != nil && !errors.Is(timelineErr, sql.ErrNoRows) {
		return timelineErr
	}
	if timelineErr == nil && job.Kind == transcribeTask {
		return nil
	}
	if errors.Is(timelineErr, sql.ErrNoRows) && !job.Confirm {
		return fmt.Errorf("%w，请确认将音频发送至平台云端转写服务", errInvalid)
	}
	if errors.Is(timelineErr, sql.ErrNoRows) && !ai.TimedReady() {
		return fmt.Errorf("%w，请检查平台句级转写配置", errMissingAI)
	}
	if job.Kind == analysisTask && (ai.Chat.Key == "" || ai.Embedding.Key == "") {
		return errMissingAI
	}
	job.ID = randomID()
	accepted, err := a.redis.SetNX(ctx, job.pendingKey(), job.ID, 6*time.Hour).Result()
	if err != nil {
		return err
	}
	if !accepted {
		return errBusy
	}
	transferred := false
	defer func() {
		if !transferred {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if job.CustomChat {
				_, _ = a.db.ExecContext(cleanup, "DELETE FROM model_task_snapshots WHERE id=?", job.ID)
			}
			_ = compareDelete.Run(cleanup, a.redis, []string{job.pendingKey()}, job.ID).Err()
		}
	}()
	if job.Kind == analysisTask {
		limit, err := a.limit.Allow(ctx, "video:analysis", redis_rate.PerMinute(10))
		if err != nil {
			return err
		}
		if limit.Allowed == 0 {
			return errLimited
		}
	}
	if job.CustomChat {
		if err := a.saveChatSnapshot(ctx, job, ai.Chat); err != nil {
			return err
		}
	}
	text := ""
	if job.Kind == analysisTask {
		text = pendingSummary
	}
	// 转写接口使用空文本表示还未完成，Vue 的轮询不会把排队文案当成结果。
	if err := a.setJobText(ctx, job, text); err != nil {
		return err
	}
	body, err := json.Marshal(job)
	if err != nil {
		return err
	}
	send, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = a.producer.SendSync(send, primitive.NewMessage(taskTopic, body).WithKeys([]string{job.ID}))
	if err != nil {
		write, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = a.setJobText(write, job, "任务提交失败")
		return err
	}
	transferred = true
	return nil
}

// consume 将业务结果写入后才确认消费。临时故障由 Broker 重新投递，
// 同一任务的 Checkpoint 让重试从最近成功的阶段继续。
func (a *App) consume(_ context.Context, messages ...*primitive.MessageExt) (consumer.ConsumeResult, error) {
	for _, message := range messages {
		var job task
		// 队列消息只携带任务标识、所属账号和分析目标。模型配置由 perform 从后端配置
		// 或个人任务快照加载，因此消费前只校验消息中实际存在的字段。
		if err := json.Unmarshal(message.Body, &job); err != nil || job.ID == "" || job.MediaID <= 0 ||
			job.OwnerID <= 0 ||
			(job.Kind != analysisTask && job.Kind != transcribeTask && job.Kind != exportTask) {
			slog.Warn("忽略格式错误的任务消息", "messageId", message.MsgId)
			continue
		}
		if job.Kind == exportTask {
			if err := a.renderExport(job); err != nil {
				return consumer.ConsumeRetryLater, nil
			}
			continue
		}
		if err := a.handleMessage(message, job); err != nil {
			slog.Warn("需要重试队列任务", "job", job.ID, "error", err)
			return consumer.ConsumeRetryLater, nil
		}
	}
	return consumer.ConsumeSuccess, nil
}

func (a *App) handleMessage(message *primitive.MessageExt, job task) error {
	ctx, cancel := context.WithTimeout(context.WithValue(a.jobCtx, accountContextKey{}, job.OwnerID), jobTimeout)
	defer cancel()
	// 同一条消息的并发投递不能重复调用模型或覆盖状态。
	return a.locked(ctx, "video:job:"+job.ID, func(ctx context.Context) error {
		owner, err := a.redis.Get(ctx, job.pendingKey()).Result()
		if errors.Is(err, redis.Nil) || (err == nil && owner != job.ID) {
			return nil
		}
		if err != nil {
			return err
		}
		report := a.jobReporter(ctx, job)
		report.Step("read", 0, 0)
		file, err := a.ownFile(ctx, job.MediaID)
		if err == nil {
			err = a.perform(ctx, file, job, report)
		}
		if errors.Is(err, errBusy) && message.ReconsumeTimes < 14 {
			report.Step("waiting", 0, 0)
			return err
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, errNotFound) {
			if !errors.Is(err, video.ErrTimedASR) && (message.ReconsumeTimes < 2 || ctx.Err() != nil) {
				report.Step("retry", int(message.ReconsumeTimes)+1, 0)
				return err
			}
			slog.Error("任务达到重试上限", "mediaId", job.MediaID, "error", err)
			failure := "任务处理失败，请重试"
			if errors.Is(err, video.ErrTimedASR) {
				failure = "任务处理失败，平台未返回有效句级时间戳"
			}
			if writeErr := a.setJobText(ctx, job, failure); writeErr != nil {
				return writeErr
			}
		}
		if err := compareDelete.Run(ctx, a.redis, []string{job.pendingKey()}, job.ID).Err(); err != nil {
			return err
		}
		if job.CustomChat {
			_, _ = a.db.ExecContext(ctx, "DELETE FROM model_task_snapshots WHERE id=? AND owner_id=?", job.ID, job.OwnerID)
		}
		return nil
	})
}

func (a *App) fingerprint(ctx context.Context, name string) (string, error) {
	info, err := a.objects.StatObject(ctx, a.config.Bucket, name, minio.StatObjectOptions{})
	if err != nil {
		return "", err
	}
	for key, fingerprint := range info.UserMetadata {
		// S3 自定义元数据的 HTTP 头名称不区分大小写。
		if strings.EqualFold(key, "content-fingerprint") && uploadIDPattern.MatchString(fingerprint) {
			return fingerprint, nil
		}
	}
	return "", errors.New("媒体缺少有效的内容指纹")
}

func (a *App) perform(ctx context.Context, file MediaFile, job task, progress video.Reporter) error {
	// 个人总结凭据固定到提交时的版本，平台转写与向量凭据只由后端提供。
	ai := a.currentAI()
	if job.CustomChat {
		model, err := a.loadChatSnapshot(ctx, job)
		if err != nil {
			return fmt.Errorf("读取任务总结配置: %w", err)
		}
		ai.Chat = model
		ai.ChatClient = personalChatClient
	}
	job.Models = ai.Models
	media := *a.media
	media.AI = &ai
	name, err := a.objectName(file)
	if err != nil {
		return err
	}
	timeline, err := a.ensureTimeline(ctx, file, &media, progress)
	if err != nil {
		return err
	}
	if job.Kind == transcribeTask {
		var lines []string
		for _, sentence := range timeline.Sentences {
			lines = append(lines, sentence.Text)
		}
		return a.setJobText(ctx, job, strings.Join(lines, "\n"))
	}
	fingerprint, err := a.fingerprint(ctx, name)
	if err != nil {
		return err
	}
	// 相同内容共享解析结果。单独的内容锁避免重复执行 FFmpeg、ASR 和 OCR。
	if err := a.locked(ctx, "video:build:"+job.segmentsKey(fingerprint), func(ctx context.Context) error {
		return a.prepareContext(ctx, name, fingerprint, job, &media, timeline, progress)
	}); err != nil {
		return err
	}
	report, err := a.analyze(ctx, fingerprint, job, &ai, progress)
	if err != nil {
		return err
	}
	progress.Step("write", 0, 0)
	return a.setJobText(ctx, job, report.Markdown())
}

func (a *App) prepareContext(ctx context.Context, name, fingerprint string, job task, media *video.Media, timeline video.Timeline, progress video.Reporter) error {
	segmentsKey, indexKey := job.segmentsKey(fingerprint), job.indexKey(fingerprint)
	segments, found, err := getJSON[[]video.Segment](ctx, a.redis, segmentsKey)
	if err != nil {
		return err
	}
	if !found {
		if err := a.withObject(ctx, name, func(path, dir string) error {
			var err error
			segments, err = media.Build(ctx, path, dir, timeline, progress)
			return err
		}); err != nil {
			return err
		}
		// 索引调用失败后先复用多模态证据，避免重新处理整个视频。
		if err := setJSON(ctx, a.redis, segmentsKey, segments, checkpointTTL); err != nil {
			return err
		}
	} else if indexed, err := a.redis.Exists(ctx, indexKey).Result(); err != nil || indexed > 0 {
		return err
	}
	chunks, err := media.AI.Index(ctx, segments, progress)
	if err != nil {
		return err
	}
	return setJSON(ctx, a.redis, indexKey, chunks, checkpointTTL)
}

func (a *App) analyze(ctx context.Context, fingerprint string, job task, ai *video.AI, progress video.Reporter) (video.Report, error) {
	segments, exists, err := getJSON[[]video.Segment](ctx, a.redis, job.segmentsKey(fingerprint))
	if err != nil {
		return video.Report{}, err
	}
	if !exists {
		return video.Report{}, errContext
	}
	chunks, indexed, err := getJSON[[]video.Chunk](ctx, a.redis, job.indexKey(fingerprint))
	if err != nil {
		return video.Report{}, err
	}
	if !indexed {
		return video.Report{}, errContext
	}
	var report video.Report
	key := job.checkpointKey(fingerprint)
	// 同一分析目标的队列消息和追问共享检查点，按目标顺序推进状态。
	err = a.locked(ctx, key+":lock", func(ctx context.Context) error {
		saved, _, err := getJSON[video.State](ctx, a.redis, key)
		if err != nil {
			return err
		}
		if job.ID != "" {
			// 总结只补全缺失的转写，不覆盖用户单独选择模型得到的转写或在途任务。
			_, err := a.db.ExecContext(ctx, "UPDATE media_files SET transcript_text=? WHERE id=? AND transcript_text IS NULL",
				transcriptText(video.Transcript(segments)), job.MediaID)
			if err != nil {
				return err
			}
		}
		report, err = ai.Run(ctx, job.Goal, segments, chunks, saved, progress, func(state video.State) error {
			return setJSON(ctx, a.redis, key, state, checkpointTTL)
		})
		return err
	})
	return report, err
}

func transcriptText(text string) string {
	if text == "" {
		return "未识别到可转写的语音内容。"
	}
	return text
}

// withObject 将私有对象下载到一次性工作目录。外部程序只读取本地文件。
func (a *App) withObject(ctx context.Context, name string, work func(path, dir string) error) error {
	dir, err := os.MkdirTemp(a.config.DataDir, "media-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "source"+objectSuffix(name))
	if err := a.copyObject(ctx, name, path); err != nil {
		return err
	}
	return work(path, dir)
}
