package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/apache/rocketmq-client-go/v2/primitive"
	"github.com/minio/minio-go/v7"
	"video-agent-platform/server/internal/video"
)

const exportTask = "export"

type editorState struct {
	Timeline video.Timeline `json:"timeline"`
	Draft    video.Draft    `json:"draft"`
	Revision int64          `json:"revision"`
	Plan     video.EditPlan `json:"plan"`
	Export   *exportState   `json:"export,omitempty"`
}
type exportState struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
}

func mediaID(r *http.Request) int64 { return idParam(r.PathValue("id")) }

func (a *App) getDraft(ctx context.Context, id int64) (video.Draft, int64, error) {
	draft := video.Draft{MinPause: 1500}
	var rev int64
	var raw []byte
	err := a.db.QueryRowContext(ctx, "SELECT draft,revision FROM edit_drafts WHERE media_id=?", id).Scan(&raw, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return draft, 0, nil
	}
	if err != nil {
		return draft, 0, err
	}
	err = json.Unmarshal(raw, &draft)
	return draft, rev, err
}

func (a *App) editor(_ http.ResponseWriter, r *http.Request) (any, error) {
	ctx, id := r.Context(), mediaID(r)
	if _, err := a.ownFile(ctx, id); err != nil {
		return nil, err
	}
	timeline, err := a.getTimeline(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errContext
	}
	if err != nil {
		return nil, err
	}
	draft, revision, err := a.getDraft(ctx, id)
	if err != nil {
		return nil, err
	}
	plan, err := video.PlanEdit(timeline, draft)
	if err != nil {
		return nil, err
	}
	state := editorState{Timeline: timeline, Draft: draft, Revision: revision, Plan: plan}
	var export exportState
	err = a.db.QueryRowContext(ctx, "SELECT id,status,progress FROM media_exports WHERE media_id=? ORDER BY revision DESC LIMIT 1", id).Scan(&export.ID, &export.Status, &export.Progress)
	if err == nil {
		state.Export = &export
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return state, nil
}

func (a *App) updateDraft(save bool) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		ctx, id := r.Context(), mediaID(r)
		if _, err := a.ownFile(ctx, id); err != nil {
			return nil, err
		}
		var input struct {
			Draft    video.Draft `json:"draft"`
			Revision int64       `json:"revision"`
		}
		if err := decodeJSON(w, r, &input); err != nil {
			return nil, err
		}
		timeline, err := a.getTimeline(ctx, id)
		if err != nil {
			return nil, err
		}
		plan, err := video.PlanEdit(timeline, input.Draft)
		if err != nil {
			return nil, fmt.Errorf("%w，%s", errInvalid, err)
		}
		if save {
			raw, err := json.Marshal(input.Draft)
			if err != nil {
				return nil, err
			}
			// 版本比较由数据库原子完成，迟到的页面不会覆盖新草稿。
			var result sql.Result
			if input.Revision == 0 {
				result, err = a.db.ExecContext(ctx, "INSERT IGNORE INTO edit_drafts(media_id,revision,draft) VALUES(?,1,?)", id, raw)
			} else {
				result, err = a.db.ExecContext(ctx, "UPDATE edit_drafts SET draft=?,revision=revision+1 WHERE media_id=? AND revision=?", raw, id, input.Revision)
			}
			if err != nil {
				return nil, err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return nil, errBusy
			}
			input.Revision++
		}
		return map[string]any{"plan": plan, "revision": input.Revision}, nil
	}
}

func (a *App) sourceVideo(w http.ResponseWriter, r *http.Request) {
	file, err := a.ownFile(r.Context(), mediaID(r))
	if err != nil {
		fail(w, err)
		return
	}
	name, err := a.objectName(file)
	if err != nil {
		fail(w, err)
		return
	}
	a.serveObject(w, r, name, file.Name, false)
}

func (a *App) serveObject(w http.ResponseWriter, r *http.Request, name, filename string, download bool) {
	obj, err := a.objects.GetObject(r.Context(), a.config.Bucket, name, minio.GetObjectOptions{})
	if err != nil {
		fail(w, err)
		return
	}
	defer obj.Close()
	info, err := obj.Stat()
	if err != nil {
		fail(w, err)
		return
	}
	// ServeContent 通过对象的 Seek 支持 Range。所有请求先校验视频归属。
	w.Header().Set("Cache-Control", "private, no-store")
	if download {
		w.Header().Set("Content-Disposition", "attachment; filename=captioned.mp4")
	}
	http.ServeContent(w, r, filename, info.LastModified, obj)
}

func (a *App) startExport(w http.ResponseWriter, r *http.Request) (value any, err error) {
	ctx, id := r.Context(), mediaID(r)
	if _, err := a.ownFile(ctx, id); err != nil {
		return nil, err
	}
	var input struct {
		Revision int64 `json:"revision"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return nil, err
	}
	err = a.locked(ctx, fmt.Sprintf("video:export-submit:%d", id), func(ctx context.Context) error {
		draft, rev, err := a.getDraft(ctx, id)
		if err != nil {
			return err
		}
		if rev == 0 || rev != input.Revision {
			return errBusy
		}
		tl, err := a.getTimeline(ctx, id)
		if err != nil {
			return err
		}
		plan, err := video.PlanEdit(tl, draft)
		if err != nil {
			return err
		}
		if len(plan.Captions) == 0 || plan.Duration <= 0 {
			return fmt.Errorf("%w，请保留至少一句字幕", errInvalid)
		}
		var export exportState
		err = a.db.QueryRowContext(ctx, "SELECT id,status,progress FROM media_exports WHERE media_id=? AND revision=?", id, rev).Scan(&export.ID, &export.Status, &export.Progress)
		if errors.Is(err, sql.ErrNoRows) {
			export = exportState{ID: randomID(), Status: "queued"}
			payload, err := json.Marshal(plan)
			if err != nil {
				return err
			}
			if _, err := a.db.ExecContext(ctx, "INSERT INTO media_exports(id,media_id,revision,plan,status) VALUES(?,?,?,?,'queued')", export.ID, id, rev, payload); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if export.Status != "failed" {
			value = export
			return nil
		} else {
			if _, err := a.db.ExecContext(ctx, "UPDATE media_exports SET status='queued',progress=0 WHERE id=?", export.ID); err != nil {
				return err
			}
			export.Status, export.Progress = "queued", 0
		}
		job := task{ID: export.ID, MediaID: id, OwnerID: accountID(ctx), Kind: exportTask}
		body, err := json.Marshal(job)
		if err != nil {
			return err
		}
		submit, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		if _, err := a.producer.SendSync(submit, primitive.NewMessage(taskTopic, body).WithKeys([]string{job.ID})); err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = a.db.ExecContext(cleanup, "UPDATE media_exports SET status='failed' WHERE id=? AND status='queued'", export.ID)
			return err
		}
		value = export
		return nil
	})
	return
}

func (a *App) ownedExport(r *http.Request) (exportState, error) {
	var s exportState
	id := r.PathValue("id")
	if !uploadIDPattern.MatchString(id) {
		return s, errNotFound
	}
	err := a.db.QueryRowContext(r.Context(), `SELECT ex.id,ex.status,ex.progress FROM media_exports ex
 JOIN media_files m ON m.id=ex.media_id WHERE ex.id=? AND m.user_id=?`, id, accountID(r.Context())).Scan(&s.ID, &s.Status, &s.Progress)
	return s, err
}

func (a *App) exportStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	return a.ownedExport(r)
}
func exportObject(id string) string { return "exports/" + id + ".mp4" }
func (a *App) downloadExport(w http.ResponseWriter, r *http.Request) {
	s, err := a.ownedExport(r)
	if err != nil {
		fail(w, err)
		return
	}
	if s.Status != "done" {
		fail(w, errContext)
		return
	}
	a.serveObject(w, r, exportObject(s.ID), "captioned.mp4", true)
}

// 渲染和删除共用媒体锁，防止删除后出现迟到的成片。全机只运行一个渲染任务。
func (a *App) renderExport(job task) error {
	ctx, cancel := context.WithTimeout(context.WithValue(a.jobCtx, accountContextKey{}, job.OwnerID), jobTimeout)
	defer cancel()
	return a.locked(ctx, "video:render-worker", func(ctx context.Context) error {
		return a.locked(ctx, fmt.Sprintf("video:asset:%d", job.MediaID), func(ctx context.Context) error {
			file, err := a.ownFile(ctx, job.MediaID)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			var raw []byte
			var status string
			err = a.db.QueryRowContext(ctx, "SELECT plan,status FROM media_exports WHERE id=? AND media_id=?", job.ID, job.MediaID).Scan(&raw, &status)
			if errors.Is(err, sql.ErrNoRows) || status == "done" || status == "failed" {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err = a.db.ExecContext(ctx, "UPDATE media_exports SET status='rendering' WHERE id=?", job.ID); err != nil {
				return err
			}
			var plan video.EditPlan
			renderErr := json.Unmarshal(raw, &plan)
			if renderErr == nil {
				name, err := a.objectName(file)
				if err != nil {
					return err
				}
				renderErr = a.withObject(ctx, name, func(source, dir string) error {
					dest, err := a.media.RenderEdit(ctx, source, dir, plan, func(p int) { _, _ = a.db.ExecContext(ctx, "UPDATE media_exports SET progress=? WHERE id=?", p, job.ID) })
					if err != nil {
						return err
					}
					result, err := os.Open(dest)
					if err != nil {
						return err
					}
					defer result.Close()
					info, err := result.Stat()
					if err != nil {
						return err
					}
					_, err = a.objects.PutObject(ctx, a.config.Bucket, exportObject(job.ID), result, info.Size(), minio.PutObjectOptions{ContentType: "video/mp4"})
					return err
				})
			}
			finish, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if renderErr != nil {
				_ = a.objects.RemoveObject(finish, a.config.Bucket, exportObject(job.ID), minio.RemoveObjectOptions{})
				_, err = a.db.ExecContext(finish, "UPDATE media_exports SET status='failed',progress=0 WHERE id=?", job.ID)
				return err
			}
			_, err = a.db.ExecContext(finish, "UPDATE media_exports SET status='done',progress=100 WHERE id=?", job.ID)
			return err
		})
	})
}
