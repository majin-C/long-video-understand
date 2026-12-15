package platform

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bsm/redislock"
	"github.com/minio/minio-go/v7"

	"video-agent-platform/server/internal/video"
)

const chunkSize = 5 << 20
const uploadTTL = 24 * time.Hour

var (
	errInvalid      = errors.New("请求参数不正确")
	errNotFound     = errors.New("文件或上传会话不存在")
	errBusy         = errors.New("任务已在后台运行")
	uploadIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	suffixPattern   = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,10}$`)
)

type uploadSession struct {
	Name   string
	Count  int
	UserID int64
}

func validName(name string) bool {
	return strings.TrimSpace(name) != "" && len([]rune(name)) <= 255
}

func objectSuffix(name string) string {
	suffix := filepath.Ext(name)
	if suffixPattern.MatchString(suffix) {
		return strings.ToLower(suffix)
	}
	return ".mp4"
}

func (a *App) uploadDir(id string) string {
	return filepath.Join(a.config.DataDir, "chunks", id)
}

func (a *App) createUpload(ctx context.Context, s uploadSession) (string, error) {
	if !validName(s.Name) || s.Count <= 0 || s.Count > 4096 {
		return "", fmt.Errorf("%w: 文件名或分片数量", errInvalid)
	}
	id := randomID()
	return id, setJSON(ctx, a.redis, "upload:session:"+id, s, uploadTTL)
}

func (a *App) session(ctx context.Context, id string) (uploadSession, error) {
	if !uploadIDPattern.MatchString(id) {
		return uploadSession{}, errNotFound
	}
	s, exists, err := getJSON[uploadSession](ctx, a.redis, "upload:session:"+id)
	if err != nil {
		return s, err
	}
	if !exists || s.UserID != accountID(ctx) {
		return s, errNotFound
	}
	return s, nil
}

func (a *App) uploadedParts(ctx context.Context, id string) ([]int, error) {
	if _, err := a.session(ctx, id); err != nil {
		return nil, err
	}
	values, err := a.redis.SMembers(ctx, "upload:parts:"+id).Result()
	if err != nil {
		return nil, err
	}
	parts := make([]int, 0, len(values))
	for _, value := range values {
		index, err := strconv.Atoi(value)
		if err != nil {
			return nil, err
		}
		parts = append(parts, index)
	}
	slices.Sort(parts)
	return parts, nil
}

func (a *App) storePart(ctx context.Context, id string, index, count int, source io.Reader) error {
	return a.locked(ctx, "upload:lock:"+id, func(ctx context.Context) error {
		s, err := a.session(ctx, id)
		if err != nil {
			return err
		}
		if count != s.Count || index < 0 || index >= count {
			return fmt.Errorf("%w: 分片编号或总数", errInvalid)
		}
		dir := a.uploadDir(id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		file, err := os.CreateTemp(dir, "incoming-")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		n, writeErr := io.Copy(file, io.LimitReader(source, chunkSize+1))
		closeErr := file.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return err
		}
		if n == 0 || n > chunkSize || (index+1 < count && n != chunkSize) {
			return fmt.Errorf("%w: 分片大小", errInvalid)
		}
		// 先把文件写完整，再登记分片。连接中断不会留下一个已确认的半成品。
		if err := os.Rename(file.Name(), filepath.Join(dir, strconv.Itoa(index))); err != nil {
			return err
		}
		key := "upload:parts:" + id
		batch := a.redis.TxPipeline()
		batch.SAdd(ctx, key, index)
		batch.Expire(ctx, key, uploadTTL)
		batch.Expire(ctx, "upload:session:"+id, uploadTTL)
		_, err = batch.Exec(ctx)
		return err
	})
}

func (a *App) completeUpload(ctx context.Context, id string, report video.Reporter) error {
	return a.locked(ctx, "upload:lock:"+id, func(ctx context.Context) error {
		s, err := a.session(ctx, id)
		if err != nil {
			return err
		}
		name := id + objectSuffix(s.Name)
		path, err := a.objectURL(name)
		if err != nil {
			return err
		}
		// 固定存储路径使客户端可以重试最后一次请求，即使上次成功响应在途中丢失。
		if _, err := a.fileByPath(ctx, path); err == nil {
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		parts, err := a.uploadedParts(ctx, id)
		if err != nil {
			return err
		}
		if len(parts) != s.Count {
			return fmt.Errorf("%w: 分片尚未上传完整", errInvalid)
		}
		dir := a.uploadDir(id)
		merged, err := os.CreateTemp(dir, "merged-")
		if err != nil {
			return err
		}
		defer os.Remove(merged.Name())
		defer merged.Close()
		// 合并进度按成功拷贝的分片推进。存入对象存储和数据库属于独立阶段。
		report.Step("merge", 0, s.Count)
		for index := 0; index < s.Count; index++ {
			part, err := os.Open(filepath.Join(dir, strconv.Itoa(index)))
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(merged, part)
			if err := errors.Join(copyErr, part.Close()); err != nil {
				return err
			}
			report.Step("merge", index+1, s.Count)
		}
		report.Step("save", 0, 0)
		if err := a.saveMedia(ctx, merged, name, s.Name, s.UserID); err != nil {
			return err
		}
		merged.Close() // Windows 需要先关闭文件，再清理分片目录。
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("清理分片目录失败", "error", err)
		}
		return nil
	})
}

func (a *App) objectURL(name string) (string, error) {
	return url.JoinPath(a.config.MinIOURL, a.config.Bucket, name)
}

func (a *App) objectName(media MediaFile) (string, error) {
	address, err := url.Parse(media.Path)
	if err != nil {
		return "", err
	}
	prefix := "/" + a.config.Bucket + "/"
	name, ok := strings.CutPrefix(address.Path, prefix)
	if !ok || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", fmt.Errorf("媒体记录中的对象路径无效")
	}
	return name, nil
}

// saveMedia 先在本地流式计算原项目使用的视频指纹，再上传对象。
// 指纹随对象元数据保存，让消费者在下载大文件前即可检索已有上下文。
func (a *App) saveMedia(ctx context.Context, file *os.File, object, name string, userID int64) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	digest := md5.New()
	size, err := io.Copy(digest, file)
	if err != nil {
		return err
	}
	if size == 0 {
		return fmt.Errorf("%w: 文件不能为空", errInvalid)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	path, err := a.objectURL(object)
	if err != nil {
		return err
	}
	if _, err := a.objects.PutObject(ctx, a.config.Bucket, object, file, size, minio.PutObjectOptions{
		UserMetadata: map[string]string{"content-fingerprint": hex.EncodeToString(digest.Sum(nil))},
	}); err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx,
		"INSERT INTO media_files (user_id,filename,status,file_path,upload_time) VALUES (NULLIF(?,0),?,'COMPLETED',?,UTC_TIMESTAMP())",
		userID, name, path)
	if err != nil {
		// 写库结果可能因连接中断而未知。确认没有持久化记录后才清理对象。
		check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, scanErr := a.fileByPath(check, path); errors.Is(scanErr, sql.ErrNoRows) {
			_ = a.objects.RemoveObject(check, a.config.Bucket, object, minio.RemoveObjectOptions{})
		} else if scanErr == nil {
			return nil
		}
	}
	return err
}

func (a *App) copyObject(ctx context.Context, name, path string) error {
	return a.objects.FGetObject(ctx, a.config.Bucket, name, path, minio.GetObjectOptions{})
}

// locked 为短临界区提供租约续期。失去租约后会取消工作，使调用方看到失败并重试。
func (a *App) locked(ctx context.Context, key string, work func(context.Context) error) error {
	const lease = 45 * time.Second
	lock, err := a.locks.Obtain(ctx, key, lease, nil)
	if errors.Is(err, redislock.ErrNotObtained) {
		return errBusy
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := lock.Refresh(ctx, lease, nil); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	err = work(ctx)
	if err == nil {
		err = context.Cause(ctx)
	}
	cancel(nil)
	<-done
	release, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_ = lock.Release(release)
	return err
}
