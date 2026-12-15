package platform

import (
	"context"
	"encoding/json"
	"fmt"

	"video-agent-platform/server/internal/video"
)

// 只有个人总结需要固定可变配置。过期快照在提交新任务时清理。
func (a *App) saveChatSnapshot(ctx context.Context, job task, model video.Model) error {
	if _, err := a.db.ExecContext(ctx, "DELETE FROM model_task_snapshots WHERE expires_at<=UTC_TIMESTAMP()"); err != nil {
		return err
	}
	raw, err := json.Marshal([3]string{model.BaseURL, model.Name, model.Key})
	if err != nil {
		return err
	}
	// 快照仅保存到服务端，读取时校验任务 ID、账号和有效期。
	_, err = a.db.ExecContext(ctx, "INSERT INTO model_task_snapshots(id,owner_id,secret,expires_at) VALUES(?,?,?,UTC_TIMESTAMP()+INTERVAL 1 DAY)", job.ID, job.OwnerID, raw)
	return err
}

func (a *App) loadChatSnapshot(ctx context.Context, job task) (video.Model, error) {
	var raw []byte
	if err := a.db.QueryRowContext(ctx, "SELECT secret FROM model_task_snapshots WHERE id=? AND owner_id=? AND expires_at>UTC_TIMESTAMP()", job.ID, job.OwnerID).Scan(&raw); err != nil {
		// 缺失快照不等价于视频已删除，必须结束任务并给出重试提示。
		return video.Model{}, fmt.Errorf("个人总结快照不可用: %v", err)
	}
	var values [3]string
	err := json.Unmarshal(raw, &values)
	return video.Model{BaseURL: values[0], Name: values[1], Key: values[2]}, err
}
