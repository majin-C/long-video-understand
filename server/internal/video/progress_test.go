package video

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDownloadProgress(t *testing.T) {
	// 分离流可以从新的零点开始，未知大小绝不沿用上一个流的分母。
	for line, want := range map[string]Progress{
		"bytes|avc1|none|1024|2048|512": {Stage: "video", Done: 1024, Total: 2048, Speed: 512},
		"bytes|none|mp4a|20|NA|NA":      {Stage: "audio", Done: 20},
		"bytes|avc1|mp4a|0|1024|NA":     {Stage: "download", Total: 1024},
		"post|Merger":                   {Stage: "convert"},
	} {
		if got, ok := downloadProgress(line); !ok || got != want {
			t.Errorf("%q 解析为 %+v，期望 %+v", line, got, want)
		}
	}
	if _, ok := downloadProgress("普通日志"); ok {
		t.Error("不应把日志转发给浏览器")
	}
}

func TestMediaProgress(t *testing.T) {
	// 生成一段带音轨的短视频，实际执行切片、抽帧和 OCR。仅语音服务使用本机响应，
	// 无需任何用户视频、模型密钥或外部模型调用。
	for _, tool := range []string{"ffmpeg", "ffprobe", "tesseract"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("本机未安装 %s", tool)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	work := t.TempDir()
	path := filepath.Join(work, "sample.mp4")
	if _, err := command(ctx, "ffmpeg", "-nostdin", "-f", "lavfi", "-i", "color=white:s=320x240:r=2:d=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:v", "mpeg4", "-c:a", "aac", path); err != nil {
		t.Fatal(err)
	}
	// 使用句级结果验证窗口证据融合，无需调用云端服务。
	media := &Media{FFmpeg: "ffmpeg", FFprobe: "ffprobe", OCR: "tesseract"}
	var mu sync.Mutex
	latest := map[string]Progress{}
	segments, err := media.Build(ctx, path, work, Timeline{Sentences: []Sentence{{Text: "测试片段", Interval: Interval{0, 1000}}}}, func(p Progress) {
		// 验证真实 FFmpeg 抽帧及 OCR 进度。
		mu.Lock()
		latest[p.Stage] = p
		mu.Unlock()
	})
	if err != nil || Transcript(segments) != "测试片段" {
		t.Fatalf("视频处理异常: %v", err)
	}
	for _, stage := range []string{"ocr"} {
		if p := latest[stage]; p.Done < 1 || p.Done != p.Total {
			t.Fatalf("%s 未完成: %+v", stage, p)
		}
	}
}

func TestLocalDownloadProgress(t *testing.T) {
	// 使用本机 HTTP 源校验实际 yt-dlp 参数和进度模板，无需访问外部视频或调用模型。
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	for _, tool := range []string{"yt-dlp", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("本机未安装 %s", tool)
		}
	}
	content := bytes.Repeat([]byte{0}, 1024*1024)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "test.mp4", time.Time{}, bytes.NewReader(content))
	}))
	defer source.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	media := &Media{YTDLP: "yt-dlp", FFmpeg: "ffmpeg"}
	var last Progress
	err := media.Download(ctx, source.URL+"/test.mp4", filepath.Join(t.TempDir(), "out.mp4"), func(p Progress) {
		if p.Total > 0 {
			last = p
		}
	})
	if err != nil || last.Done != int64(len(content)) || last.Total != last.Done {
		t.Fatalf("本地下载进度不完整: %+v, %v", last, err)
	}
}
