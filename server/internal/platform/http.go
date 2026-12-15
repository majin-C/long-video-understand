package platform

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/minio/minio-go/v7"
	"golang.org/x/crypto/bcrypt"

	"video-agent-platform/server/internal/video"
)

var (
	errLimited   = errors.New("系统繁忙，请稍后再试")
	errContext   = errors.New("视频尚未完成上下文构建")
	errMissingAI = errors.New("模型密钥未配置")
)

func randomID() string {
	var bytes [16]byte
	rand.Read(bytes[:])
	return hex.EncodeToString(bytes[:])
}

// Handler 按现有 Vue 页面使用的路径和响应格式提供接口。
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, "ok") })
	// 模型设置由登录会话绑定到个人账号。
	mux.HandleFunc("GET /models", send(a.models))
	mux.HandleFunc("PUT /models", send(a.saveModels))
	mux.HandleFunc("POST /user/login", a.auth(false))
	mux.HandleFunc("POST /user/register", a.auth(true))
	mux.HandleFunc("GET /user/me", send(a.me))
	mux.HandleFunc("POST /user/logout", send(a.logout))
	mux.HandleFunc("POST /media/init-upload", send(a.initUpload))
	mux.HandleFunc("GET /media/upload-status", send(a.uploadStatus))
	mux.HandleFunc("POST /media/upload-chunk", send(a.uploadChunk))
	mux.HandleFunc("POST /media/complete-upload", streamImport(a.finishUpload))
	mux.HandleFunc("POST /media/upload", send(a.directUpload))
	mux.HandleFunc("POST /media/upload-url", streamImport(a.urlUpload))
	mux.HandleFunc("GET /media/list", send(a.list))
	mux.HandleFunc("DELETE /media/delete", send(a.delete))
	mux.HandleFunc("POST /debug/ai", send(a.createTask(analysisTask)))
	mux.HandleFunc("POST /debug/transcribe", send(a.createTask(transcribeTask)))
	mux.HandleFunc("POST /debug/follow-up", send(a.followUp))
	mux.HandleFunc("GET /debug/download", a.downloadAudio)
	mux.HandleFunc("POST /media/{id}/transcript", send(a.requestTimeline))
	mux.HandleFunc("GET /media/{id}/editor", send(a.editor))
	mux.HandleFunc("GET /media/{id}/source", a.sourceVideo)
	mux.HandleFunc("POST /media/{id}/preview", send(a.updateDraft(false)))
	mux.HandleFunc("PUT /media/{id}/draft", send(a.updateDraft(true)))
	mux.HandleFunc("POST /media/{id}/exports", send(a.startExport))
	mux.HandleFunc("GET /exports/{id}", send(a.exportStatus))
	mux.HandleFunc("GET /exports/{id}/download", a.downloadExport)
	return a.authenticated(mux)
}

type endpoint func(http.ResponseWriter, *http.Request) (any, error)

func send(handler endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value, err := handler(w, r)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, value)
	}
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	if text, ok := value.(string); ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalid):
		reply(w, http.StatusBadRequest, "❌ "+err.Error())
	case errors.Is(err, errNotFound), errors.Is(err, sql.ErrNoRows):
		reply(w, http.StatusNotFound, "❌ 文件或上传会话不存在")
	case errors.Is(err, errBusy), errors.Is(err, errContext):
		reply(w, http.StatusConflict, "⚠️ "+err.Error())
	case errors.Is(err, errLimited):
		reply(w, http.StatusTooManyRequests, "⚠️ "+err.Error())
	case errors.Is(err, errMissingAI):
		reply(w, http.StatusServiceUnavailable, "⚠️ "+err.Error())
	default:
		slog.Error("请求失败", "error", err)
		reply(w, http.StatusInternalServerError, "❌ 操作失败，请查看后端日志")
	}
}

func asInt(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil {
		return -1
	}
	return n
}

func idParam(value string) int64 {
	n, _ := strconv.ParseInt(value, 10, 64)
	return max(n, 0)
}

func (a *App) initUpload(_ http.ResponseWriter, r *http.Request) (any, error) {
	query := r.URL.Query()
	return a.createUpload(r.Context(), uploadSession{Name: query.Get("filename"), Count: asInt(query.Get("totalChunks")), UserID: accountID(r.Context())})
}

func (a *App) uploadStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	return a.uploadedParts(r.Context(), r.URL.Query().Get("uploadId"))
}

func (a *App) uploadChunk(w http.ResponseWriter, r *http.Request) (any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, chunkSize+(64<<10))
	if err := r.ParseMultipartForm(chunkSize); err != nil {
		return nil, errInvalid
	}
	defer r.MultipartForm.RemoveAll()
	source, _, err := r.FormFile("file")
	if err != nil {
		return nil, errInvalid
	}
	defer source.Close()
	err = a.storePart(r.Context(), r.FormValue("uploadId"), asInt(r.FormValue("chunkIndex")), asInt(r.FormValue("totalChunks")), source)
	return "Chunk uploaded", err
}

func (a *App) finishUpload(_ http.ResponseWriter, r *http.Request, report video.Reporter) error {
	return a.completeUpload(r.Context(), r.URL.Query().Get("uploadId"), report)
}

func (a *App) directUpload(w http.ResponseWriter, r *http.Request) (any, error) {
	// 大文件超过内存阈值后，multipart 由标准库写入临时文件。
	r.Body = http.MaxBytesReader(w, r.Body, 20<<30)
	if err := r.ParseMultipartForm(chunkSize); err != nil {
		return nil, errInvalid
	}
	defer r.MultipartForm.RemoveAll()
	source, header, err := r.FormFile("file")
	if err != nil {
		return nil, errInvalid
	}
	defer source.Close()
	if !validName(header.Filename) {
		return nil, errInvalid
	}
	temp, err := os.CreateTemp(a.config.DataDir, "upload-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if _, err := io.Copy(temp, source); err != nil {
		return nil, err
	}
	user := accountID(r.Context())
	return "Upload success", a.saveMedia(r.Context(), temp, randomID()+objectSuffix(header.Filename), header.Filename, user)
}

func (a *App) urlUpload(w http.ResponseWriter, r *http.Request, report video.Reporter) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseMultipartForm(64 << 10); err != nil {
		return errInvalid
	}
	defer r.MultipartForm.RemoveAll()
	address, err := url.Parse(strings.TrimSpace(r.FormValue("url")))
	if err != nil || address.Hostname() == "" || address.User != nil || (address.Scheme != "http" && address.Scheme != "https") {
		return fmt.Errorf("%w: 请输入合法的 HTTP(S) 视频链接", errInvalid)
	}
	dir, err := os.MkdirTemp(a.config.DataDir, "url-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "video.mp4")
	report.Step("resolve", 0, 0)
	if err := a.media.Download(r.Context(), address.String(), path, report); err != nil {
		return err
	}
	report.Step("save", 0, 0)
	videoFile, err := os.Open(path)
	if err != nil {
		return err
	}
	defer videoFile.Close()
	id := randomID()
	return a.saveMedia(r.Context(), videoFile, id+".mp4", "WEB_"+id+".mp4", accountID(r.Context()))
}

func (a *App) list(_ http.ResponseWriter, r *http.Request) (any, error) {
	return a.listFiles(r.Context(), accountID(r.Context()))
}

func (a *App) delete(_ http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	query := r.URL.Query()
	file, err := a.ownFile(ctx, idParam(query.Get("id")))
	if err != nil {
		return nil, err
	}
	err = a.locked(ctx, fmt.Sprintf("video:asset:%d", file.ID), func(ctx context.Context) error {
		name, err := a.objectName(file)
		if err != nil {
			return err
		}
		rows, err := a.db.QueryContext(ctx, "SELECT id FROM media_exports WHERE media_id=?", file.ID)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			names = append(names, exportObject(id))
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, object := range append(names, name) {
			if err := a.objects.RemoveObject(ctx, a.config.Bucket, object, minio.RemoveObjectOptions{}); err != nil {
				return err
			}
		}
		_, err = a.db.ExecContext(ctx, "DELETE FROM media_files WHERE id=? AND user_id=?", file.ID, accountID(ctx))
		return err
	})
	return "删除成功", err
}

func (a *App) createTask(kind string) endpoint {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if err := onlyQuery(r, "id", "goal", "confirm"); err != nil {
			return nil, err
		}
		query := r.URL.Query()
		id := idParam(query.Get("id"))
		if id == 0 {
			return nil, errInvalid
		}
		goal := strings.TrimSpace(query.Get("goal"))
		if goal == "" {
			goal = defaultGoal
		}
		if utf8.RuneCountInString(goal) > 500 {
			return nil, errInvalid
		}
		// 型号由后端在入队时统一绑定，页面只提交视频和分析目标。
		err := a.submit(r.Context(), task{Kind: kind, MediaID: id, Goal: goal, Confirm: query.Get("confirm") == "true"})
		return "✅ 任务已投递至 RocketMQ！", err
	}
}

func (a *App) followUp(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := onlyQuery(r, "id", "question"); err != nil {
		return nil, err
	}
	question := strings.TrimSpace(r.URL.Query().Get("question"))
	if question == "" || utf8.RuneCountInString(question) > 500 {
		return nil, errInvalid
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	file, err := a.ownFile(ctx, idParam(r.URL.Query().Get("id")))
	if err != nil {
		return nil, err
	}
	name, err := a.objectName(file)
	if err != nil {
		return nil, err
	}
	fingerprint, err := a.fingerprint(ctx, name)
	if err != nil {
		return nil, err
	}
	// 同一次追问使用同一份服务配置构造索引键并调用模型，避免混用不同维度的向量。
	ai := a.currentAI()
	chat, custom, err := a.personalChat(ctx, accountID(ctx))
	if err != nil {
		return nil, err
	}
	ai.Chat = chat
	if custom {
		ai.ChatClient = personalChatClient
	}
	if ai.Chat.Key == "" || ai.Embedding.Key == "" {
		return nil, errMissingAI
	}
	job := task{OwnerID: accountID(ctx), MediaID: file.ID, Goal: question, Models: ai.Models}
	report, err := a.analyze(ctx, fingerprint, job, &ai, nil)
	return report.Markdown(), err
}

func (a *App) downloadAudio(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	file, err := a.ownFile(ctx, idParam(r.URL.Query().Get("id")))
	if err != nil {
		fail(w, err)
		return
	}
	object, err := a.objectName(file)
	if err != nil {
		fail(w, err)
		return
	}
	err = a.withObject(ctx, object, func(path, dir string) error {
		output := filepath.Join(dir, "audio.mp3")
		if err := a.media.Audio(ctx, path, output); err != nil {
			return err
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Disposition", `attachment; filename="audio.mp3"`)
		http.ServeFile(w, r, output)
		return nil
	})
	if err != nil {
		fail(w, err)
	}
}

func (a *App) auth(register bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Username, Password, Nickname string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&input); err != nil {
			reply(w, http.StatusOK, map[string]any{"code": 400, "msg": "账号数据格式无效"})
			return
		}
		input.Username = strings.TrimSpace(input.Username)
		if input.Username == "" || input.Password == "" || len(input.Password) > 72 ||
			utf8.RuneCountInString(input.Username) > 100 || utf8.RuneCountInString(input.Nickname) > 100 {
			reply(w, http.StatusOK, map[string]any{"code": 400, "msg": "请检查账号、昵称或密码长度"})
			return
		}
		ctx := r.Context()
		var err error
		if register {
			err = a.register(ctx, input.Username, input.Password, input.Nickname)
			if err == nil {
				reply(w, http.StatusOK, map[string]any{"code": 200, "msg": "注册成功"})
				return
			}
			var duplicate *mysql.MySQLError
			if errors.As(err, &duplicate) && duplicate.Number == 1062 {
				reply(w, http.StatusOK, map[string]any{"code": 400, "msg": "该账号已存在"})
				return
			}
		} else {
			var id int64
			var hash, nickname, role string
			err = a.db.QueryRowContext(ctx, "SELECT id,password,nickname,role FROM users WHERE username=?", input.Username).Scan(&id, &hash, &nickname, &role)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) != nil) {
				reply(w, http.StatusOK, map[string]any{"code": 401, "msg": "账号或密码错误"})
				return
			}
			if err == nil {
				err = a.startSession(w, r, id)
			}
			if err == nil {
				user := map[string]any{"id": id, "username": input.Username, "nickname": nickname, "role": role}
				reply(w, http.StatusOK, map[string]any{"code": 200, "msg": "登录成功", "userInfo": user})
				return
			}
		}
		slog.Error("账号请求失败", "error", err)
		reply(w, http.StatusOK, map[string]any{"code": 500, "msg": "账号操作失败，请重试"})
	}
}

func (a *App) register(ctx context.Context, username, password, nickname string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if strings.TrimSpace(nickname) == "" {
		nickname = username
	}
	// 密码列只保存哈希，登录响应只包含 Vue 页面用于显示的用户信息。
	_, err = a.db.ExecContext(ctx, "INSERT INTO users (username,password,nickname,role) VALUES (?,?,?,'USER')", username, hash, nickname)
	return err
}
