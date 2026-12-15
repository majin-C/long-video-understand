package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"video-agent-platform/server/internal/video"
)

type MediaFile struct {
	ID           int64            `json:"id"`
	UserID       *int64           `json:"userId"`
	Name         string           `json:"filename"`
	Status       string           `json:"status"`
	Path         string           `json:"filePath"`
	Summary      *string          `json:"aiSummary"`
	Transcript   *string          `json:"transcriptText"`
	Cover        *string          `json:"coverUrl"`
	Uploaded     time.Time        `json:"uploadTime"`
	TextProgress []video.Progress `json:"textProgress,omitempty"`
	AIProgress   []video.Progress `json:"aiProgress,omitempty"`
}

const fileFields = "id,user_id,filename,status,file_path,ai_summary,transcript_text,cover_url,upload_time"

type scanner interface{ Scan(...any) error }

func scanFile(row scanner) (file MediaFile, err error) {
	err = row.Scan(&file.ID, &file.UserID, &file.Name, &file.Status, &file.Path, &file.Summary, &file.Transcript, &file.Cover, &file.Uploaded)
	return
}

func (a *App) getFile(ctx context.Context, id int64) (MediaFile, error) {
	return scanFile(a.db.QueryRowContext(ctx, "SELECT "+fileFields+" FROM media_files WHERE id=?", id))
}

func (a *App) fileByPath(ctx context.Context, path string) (MediaFile, error) {
	return scanFile(a.db.QueryRowContext(ctx, "SELECT "+fileFields+" FROM media_files WHERE file_path=? LIMIT 1", path))
}

func (a *App) listFiles(ctx context.Context, user int64) ([]MediaFile, error) {
	// 返回空数组，调用端可以直接渲染 .length 和倒序列表。
	items := make([]MediaFile, 0)
	if user == 0 {
		return items, nil
	}
	rows, err := a.db.QueryContext(ctx, "SELECT "+fileFields+" FROM media_files WHERE user_id=? ORDER BY id DESC", user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	a.attachProgress(ctx, items)
	return items, nil
}

func setJSON(ctx context.Context, r *redis.Client, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return r.Set(ctx, key, data, ttl).Err()
}

func getJSON[T any](ctx context.Context, r *redis.Client, key string) (value T, found bool, err error) {
	data, err := r.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return value, false, nil
	}
	if err != nil {
		return value, false, err
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, false, fmt.Errorf("解析 Redis 数据: %w", err)
	}
	return value, true, nil
}

func (a *App) setJobText(ctx context.Context, job task, value string) error {
	// 异步转写和 Agent 分析可并发完成，各自仅写自己的结果列。
	sqlText := "UPDATE media_files SET ai_summary=? WHERE id=? AND user_id=?"
	if job.Kind == transcribeTask {
		sqlText = "UPDATE media_files SET transcript_text=? WHERE id=? AND user_id=?"
	}
	_, err := a.db.ExecContext(ctx, sqlText, value, job.MediaID, job.OwnerID)
	return err
}
