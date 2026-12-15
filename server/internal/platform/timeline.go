package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"video-agent-platform/server/internal/video"
)

func (a *App) getTimeline(ctx context.Context, id int64) (video.Timeline, error) {
	var data []byte
	var timeline video.Timeline
	if err := a.db.QueryRowContext(ctx, "SELECT timeline FROM media_timelines WHERE media_id=?", id).Scan(&data); err != nil {
		return timeline, err
	}
	err := json.Unmarshal(data, &timeline)
	return timeline, err
}

// 转写、总结和编辑器共享同一个媒体锁。只有完整的时间轴与全文同时写入数据库。
func (a *App) ensureTimeline(ctx context.Context, file MediaFile, media *video.Media, report video.Reporter) (timeline video.Timeline, err error) {
	timeline, err = a.getTimeline(ctx, file.ID)
	if !errors.Is(err, sql.ErrNoRows) {
		return
	}
	err = a.locked(ctx, fmt.Sprintf("video:timeline:%d", file.ID), func(ctx context.Context) error {
		current, readErr := a.getTimeline(ctx, file.ID)
		if readErr == nil {
			timeline = current
			return nil
		}
		if !errors.Is(readErr, sql.ErrNoRows) {
			return readErr
		}
		name, err := a.objectName(file)
		if err != nil {
			return err
		}
		if err := a.withObject(ctx, name, func(path, dir string) error {
			timeline, err = media.TimedTranscript(ctx, path, dir, report)
			return err
		}); err != nil {
			return err
		}
		data, err := json.Marshal(timeline)
		if err != nil {
			return err
		}
		full := make([]string, 0, len(timeline.Sentences))
		for _, sentence := range timeline.Sentences {
			full = append(full, sentence.Text)
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, "INSERT INTO media_timelines(media_id,timeline) VALUES(?,?)", file.ID, data); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE media_files SET transcript_text=? WHERE id=? AND user_id=?", strings.Join(full, "\n"), file.ID, accountID(ctx)); err != nil {
			return err
		}
		return tx.Commit()
	})
	return
}
func (a *App) requestTimeline(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return nil, err
	}
	err := a.submit(r.Context(), task{Kind: transcribeTask, MediaID: mediaID(r), Confirm: input.Confirm})
	return "已提交转写任务", err
}
