package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bsm/redislock"
	"github.com/redis/go-redis/v9"
	"video-agent-platform/server/internal/video"
)

// 使用临时账号和独立 Redis 会话验证真实 SQL 与授权边界。不会调用模型或触碰已有视频。
func TestAccountIsolationIntegration(t *testing.T) {
	dsn, redisURL := os.Getenv("TEST_MYSQL_DSN"), os.Getenv("TEST_REDIS_URL")
	if dsn == "" || redisURL == "" {
		t.Skip("未提供测试数据库与 Redis")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	opt, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal(err)
	}
	cache := redis.NewClient(opt)
	defer cache.Close()
	ai := video.AI{Models: video.Models{Chat: video.Model{Name: "platform-default", Key: "platform-test"}}}
	app := &App{db: db, redis: cache, locks: redislock.New(cache), ai: ai}
	handler := app.Handler()
	ctx := context.Background()
	send := func(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	login := func() (int64, *http.Cookie) {
		name := "spec-test-" + randomID()
		if err := app.register(ctx, name, "fixture-pass", "fixture"); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := db.QueryRow("SELECT id FROM users WHERE username=?", name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			conn, err := sql.Open("mysql", dsn)
			if err != nil {
				return
			}
			defer conn.Close()
			conn.Exec("DELETE FROM media_files WHERE user_id=?", id)
			conn.Exec("DELETE FROM users WHERE id=? AND username=?", id, name)
		})
		payload, _ := json.Marshal(map[string]string{"username": name, "password": "fixture-pass"})
		rec := send("POST", "/user/login", string(payload), nil)
		list := rec.Result().Cookies()
		if len(list) != 1 {
			t.Fatalf("登录失败：%s", rec.Body)
		}
		c := list[0]
		t.Cleanup(func() {
			temp := redis.NewClient(opt)
			defer temp.Close()
			_ = temp.Del(ctx, "session:"+c.Value).Err()
		})
		return id, c
	}
	first, a := login()
	_, b := login()
	// 使用公网 IP 验证保存流程，测试不会发起模型调用。
	recSave := send("PUT", "/models", `{"chat":{"mode":"custom","baseURL":"https://1.1.1.1/v1","name":"fixture-personal","apiKey":"fixture-private-key"}}`, a)
	if recSave.Code != 200 || strings.Contains(recSave.Body.String(), "fixture-private-key") {
		t.Fatalf("保存接口 HTTP %d", recSave.Code)
	}
	var stored string
	if err := db.QueryRow("SELECT secret FROM user_model_settings WHERE user_id=?", first).Scan(&stored); err != nil || stored != "fixture-private-key" {
		t.Fatal("未按账号直接保存 API Key")
	}
	one, two := send("GET", "/models", "", a), send("GET", "/models", "", b)
	if one.Code != 200 || two.Code != 200 || !strings.Contains(one.Body.String(), "fixture-personal") ||
		strings.Contains(two.Body.String(), "fixture-personal") || strings.Contains(one.Body.String(), "fixture-private-key") {
		t.Fatal("模型配置跨账号或回显密钥")
	}
	rec := send("PUT", "/models", `{"chat":{"mode":"platform"}}`, a)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "platform-default") {
		t.Fatalf("恢复默认失败：%s", rec.Body)
	}
	fixture, err := db.Exec("INSERT INTO media_files(user_id,filename,status,file_path) VALUES(?,?,'COMPLETED',?)", first, "test.mp4", "https://test.invalid/"+randomID())
	if err != nil {
		t.Fatal(err)
	}
	media, err := fixture.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/debug/download?id=" + strconv.FormatInt(media, 10), "/media/" + strconv.FormatInt(media, 10) + "/source", "/media/" + strconv.FormatInt(media, 10) + "/editor"} {
		if rec := send("GET", path, "", b); rec.Code != 404 {
			t.Fatalf("越权：%s HTTP %d", path, rec.Code)
		}
	}
	if rec := send("POST", "/debug/ai?id="+strconv.FormatInt(media, 10)+"&confirm=true", "", b); rec.Code != 404 {
		t.Fatalf("越权入队：%d", rec.Code)
	}
	if rec := send("POST", "/user/logout", "", a); rec.Code != 200 {
		t.Fatalf("退出失败：%d", rec.Code)
	}
	if rec := send("GET", "/models", "", a); rec.Code != 401 {
		t.Fatalf("已撤销会话仍可访问：%d", rec.Code)
	}
}

// 通过正在运行的前端代理验证真实的上传、草稿版本、RocketMQ 渲染和 MinIO 下载。
// 仅为本次生成的合成视频注入模拟识别结果，避免向云端传音频或产生费用。
func TestCaptionedExportIntegration(t *testing.T) {
	base, dsn := os.Getenv("TEST_APP_URL"), os.Getenv("TEST_MYSQL_DSN")
	if base == "" || dsn == "" {
		t.Skip("未提供测试应用和数据库")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg 不可用")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "sample.mp4")
	if output, err := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=blue:s=320x240:r=25:d=4",
		"-f", "lavfi", "-i", "sine=f=440:d=4", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", source).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	jar, _ := cookiejar.New(nil)
	httpClient := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	do := func(method, path, kind string, body io.Reader, expected int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if kind != "" {
			req.Header.Set("Content-Type", kind)
		}
		res, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		if err != nil || res.StatusCode != expected {
			t.Fatalf("%s %s HTTP %d: %s %v", method, path, res.StatusCode, data, err)
		}
		return data
	}
	name := "editor-test-" + randomID()
	auth := func(path string) {
		payload, _ := json.Marshal(map[string]string{"username": name, "password": "sample-editor-pass"})
		var result struct{ Code int }
		if err := json.Unmarshal(do("POST", path, "application/json", bytes.NewReader(payload), 200), &result); err != nil || result.Code != 200 {
			t.Fatalf("账号操作失败 %s", path)
		}
	}
	auth("/user/register")
	auth("/user/login")
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer db.Exec("DELETE FROM users WHERE username=?", name)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	field, err := form.CreateFormFile("file", "editor-fixture.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = field.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	do("POST", "/media/upload", form.FormDataContentType(), &buf, 200)
	cookies := do("GET", "/media/list", "", nil, 200)
	var list []MediaFile
	if err := json.Unmarshal(cookies, &list); err != nil || len(list) != 1 {
		t.Fatalf("上传结果错误：%s", cookies)
	}
	id := list[0].ID
	prefix := "/media/" + strconv.FormatInt(id, 10)
	defer func() {
		req, _ := http.NewRequest("DELETE", base+"/media/delete?id="+strconv.FormatInt(id, 10), nil)
		for i := 0; i < 10; i++ {
			res, err := httpClient.Do(req)
			if err != nil {
				break
			}
			res.Body.Close()
			if res.StatusCode == 200 || res.StatusCode == 404 {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Error("无法清理本次生成的测试视频")
	}()
	tl := video.Timeline{Duration: 4000, Sentences: []video.Sentence{
		{ID: 1, Interval: video.Interval{Start: 200, End: 1000}, Text: "删掉这句"},
		{ID: 2, Interval: video.Interval{Start: 2200, End: 3600}, Text: "中文字幕"},
	}}
	rawTimeline, _ := json.Marshal(tl)
	if _, err := db.Exec("INSERT INTO media_timelines(media_id,timeline) VALUES(?,?)", id, rawTimeline); err != nil {
		t.Fatal(err)
	}
	do("GET", prefix+"/editor", "", nil, 200)
	draft := `{"draft":{"deleted":[1],"minPauseMs":1500},"revision":0}`
	do("PUT", prefix+"/draft", "application/json", strings.NewReader(draft), 200)
	do("PUT", prefix+"/draft", "application/json", strings.NewReader(draft), 409)
	var job exportState
	request := `{"revision":1}`
	if err := json.Unmarshal(do("POST", prefix+"/exports", "application/json", strings.NewReader(request), 200), &job); err != nil || job.ID == "" {
		t.Fatal("未返回导出任务")
	}
	var duplicate exportState
	if err := json.Unmarshal(do("POST", prefix+"/exports", "application/json", strings.NewReader(request), 200), &duplicate); err != nil || duplicate.ID != job.ID {
		t.Fatal("重复提交没有复用任务")
	}
	path := "/exports/" + job.ID
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		if err := json.Unmarshal(do("GET", path, "", nil, http.StatusOK), &job); err != nil {
			t.Fatal(err)
		}
		if job.Status == "done" {
			content := do("GET", path+"/download", "", nil, 200)
			if len(content) < 12 || string(content[4:8]) != "ftyp" {
				t.Fatal("返回结果不是 MP4")
			}
			t.Logf("RocketMQ 带字幕导出任务完成，得到 %d 字节 MP4", len(content))
			return
		}
		if job.Status == "failed" {
			t.Fatal("渲染任务失败")
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal(fmt.Errorf("等待导出超时，最后状态 %s", job.Status))
}
