package platform

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/apache/rocketmq-client-go/v2"
	"github.com/bsm/redislock"
	"github.com/go-redis/redis_rate/v10"
	"github.com/go-sql-driver/mysql"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/redis/go-redis/v9"

	"video-agent-platform/server/internal/video"
)

//go:embed schema.sql
var schema string

type Config struct {
	Addr, MySQL, RedisURL                      string
	MinIOURL, MinIOAccess, MinIOSecret, Bucket string
	RocketMQ, DataDir                          string
	FFmpeg, FFprobe, OCR, YTDLP                string
	Models                                     video.Models
}

// ConfigFromEnv 读取启动环境。模型设置在 Open 中再由本地文件中已保存的字段覆盖。
func ConfigFromEnv() Config {
	value := func(key, defaultValue string) string {
		if v, ok := os.LookupEnv(key); ok {
			return v
		}
		return defaultValue
	}
	// 三组环境变量互不引用，更新某个服务不会改变另两个服务的目的地址或凭据。
	model := func(prefix, name string) video.Model {
		return video.Model{BaseURL: value(prefix+"_BASE_URL", "https://api.siliconflow.cn/v1"),
			Name: value(prefix+"_MODEL", name), Key: os.Getenv(prefix + "_API_KEY")}
	}
	return Config{
		Addr:        value("APP_ADDR", "127.0.0.1:9090"),
		MySQL:       value("MYSQL_DSN", "root:root@tcp(127.0.0.1:3307)/media_db"),
		RedisURL:    value("REDIS_URL", "redis://127.0.0.1:6379/0"),
		MinIOURL:    value("MINIO_URL", "http://127.0.0.1:9000"),
		MinIOAccess: value("MINIO_ACCESS_KEY", "minioadmin"),
		MinIOSecret: value("MINIO_SECRET_KEY", "minioadmin"),
		Bucket:      value("MINIO_BUCKET", "media"),
		RocketMQ:    value("ROCKETMQ_NAMESERVER", "127.0.0.1:9876"),
		DataDir:     value("VIDEO_DATA_DIR", "data"),
		FFmpeg:      value("FFMPEG_PATH", "ffmpeg"),
		FFprobe:     value("FFPROBE_PATH", "ffprobe"),
		OCR:         value("TESSERACT_PATH", "tesseract"),
		YTDLP:       value("YTDLP_PATH", "yt-dlp"),
		Models: video.Models{
			Chat:      model("AI_CHAT", "deepseek-ai/DeepSeek-R1-Distill-Qwen-32B"),
			ASR:       model("AI_ASR", "TeleAI/TeleSpeechASR"),
			Embedding: model("AI_EMBEDDING", "BAAI/bge-m3"),
		},
	}
}

type App struct {
	config  Config
	db      *sql.DB
	redis   *redis.Client
	locks   *redislock.Client
	limit   *redis_rate.Limiter
	objects *minio.Client
	media   *video.Media
	// 启动时读取平台模型，业务请求持有独立的模型配置副本。
	ai         video.AI
	envFile    string
	producer   rocketmq.Producer
	consumer   rocketmq.PushConsumer
	jobCtx     context.Context
	cancelJobs context.CancelFunc
}

func Open(ctx context.Context, cfg Config) (_ *App, err error) {
	// FFmpeg 与 yt-dlp 需要绝对工作文件路径，避免把相对路径误解为输入地址。
	cfg.DataDir, err = filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, err
	}
	// 和本地启动命令一致，配置文件固定在后端工作目录，前端不能指定写入路径。
	a := &App{config: cfg, envFile: ".local-env.ps1"}
	if err := a.loadModels(); err != nil {
		return nil, fmt.Errorf("读取本地模型设置: %w", err)
	}
	a.jobCtx, a.cancelJobs = context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			a.Close()
		}
	}()
	mysqlConfig, err := mysql.ParseDSN(cfg.MySQL)
	if err != nil {
		return nil, fmt.Errorf("MySQL 配置: %w", err)
	}
	mysqlConfig.ParseTime = true
	mysqlConfig.MultiStatements = true
	mysqlConfig.Timeout = 5 * time.Second
	connector, err := mysql.NewConnector(mysqlConfig)
	if err != nil {
		return nil, err
	}
	a.db = sql.OpenDB(connector)
	a.db.SetMaxOpenConns(16)
	a.db.SetConnMaxLifetime(10 * time.Minute)
	if _, err = a.db.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("初始化 MySQL 表: %w", err)
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, err
	}
	a.redis = redis.NewClient(opts)
	if err := a.redis.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("连接 Redis: %w", err)
	}
	a.locks = redislock.New(a.redis)
	a.limit = redis_rate.NewLimiter(a.redis)
	endpoint, err := url.Parse(cfg.MinIOURL)
	if err != nil {
		return nil, err
	}
	if endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return nil, errors.New("MINIO_URL 必须是 HTTP 或 HTTPS 地址")
	}
	a.objects, err = minio.New(endpoint.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.MinIOAccess, cfg.MinIOSecret, ""),
		Secure: endpoint.Scheme == "https",
	})
	if err != nil {
		return nil, err
	}
	exists, err := a.objects.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("访问 MinIO: %w", err)
	}
	if !exists {
		if err := a.objects.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{}); err != nil {
			var response minio.ErrorResponse
			if !errors.As(err, &response) || response.Code != "BucketAlreadyOwnedByYou" {
				return nil, err
			}
		}
	}
	// 下载与提取音频无需模型。进入分析任务时再绑定该任务的服务地址、密钥和型号。
	a.media = &video.Media{FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe, OCR: cfg.OCR, YTDLP: cfg.YTDLP}
	if err := a.openQueue(); err != nil {
		return nil, fmt.Errorf("启动 RocketMQ: %w", err)
	}
	return a, nil
}

func (a *App) Close() {
	a.cancelJobs()
	if a.consumer != nil {
		_ = a.consumer.Shutdown()
	}
	if a.producer != nil {
		_ = a.producer.Shutdown()
	}
	if a.redis != nil {
		_ = a.redis.Close()
	}
	if a.db != nil {
		_ = a.db.Close()
	}
}
