package video

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTimedResponse(t *testing.T) {
	// 相同最终句重复投递只写一次，中间句不得出现在时间轴上。
	input := `data: {"output":{"sentence":{"sentence_id":1,"sentence_end":false,"text":"第一"}}}

data: {"output":{"text":"第一句。","sentence":{"sentence_id":1,"sentence_end":true,"begin_time":500,"end_time":2500,"text":"第一句。"}}}

data: {"output":{"text":"第一句。","sentence":{"sentence_id":1,"sentence_end":true,"begin_time":500,"end_time":2500,"text":"第一句。"}}}

data: {"output":{"text":"第一句。第二句。","sentence":{"sentence_id":2,"sentence_end":true,"begin_time":3000,"end_time":4500,"text":"第二句。"}}}
`
	out, err := parseTimed(strings.NewReader(input), true, 60200, 60000)
	if err != nil || len(out) != 2 || out[0].Start != 60700 || out[0].End != 62700 {
		t.Fatalf("结果 %+v，错误 %v", out, err)
	}
	if _, err = parseTimed(strings.NewReader(`{"output":{"text":"只有全文"}}`), false, 0, 3000); err == nil {
		t.Fatal("接受了纯文本")
	}
}

func TestPlanAndCaptionedExport(t *testing.T) {
	tl := Timeline{Duration: 12000, Sentences: []Sentence{
		{ID: 1, Interval: Interval{2000, 4000}, Text: "删除"},
		{ID: 2, Interval: Interval{4500, 5000}, Text: "仍在"},
		{ID: 3, Interval: Interval{8000, 10000}, Text: "中文字幕 Caption"},
	}, Silence: []Interval{{5000, 8000}}}
	// 把字幕从画面下方移动到左上方，验证导出计划和成片都采用草稿位置。
	draft := Draft{Deleted: []int{1, 1}, Compress: true, MinPause: 1500, CaptionOffset: CaptionOffset{X: -22, Y: -53}}
	p, err := PlanEdit(tl, draft)
	if err != nil || p.Duration != 7400 || len(p.Captions) != 2 || p.Captions[1].Start != 3400 || p.Captions[1].End != 5400 {
		t.Fatalf("剪后时长或字幕坐标错误: %+v %v", p, err)
	}
	if p.CaptionOffset != draft.CaptionOffset {
		t.Fatalf("导出计划未保留草稿的字幕位置: %+v", p.CaptionOffset)
	}
	draft.CaptionOffset.X = 100
	if _, err := PlanEdit(tl, draft); err == nil {
		t.Fatal("接受了画面外的字幕位置")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未安装 FFmpeg")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("未安装 FFprobe")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mp4")
	ctx := context.Background()
	if _, err := command(ctx, "ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "color=blue:s=320x240:r=25:d=12", "-f", "lavfi", "-i", "sine=f=440:d=12", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", source); err != nil {
		t.Fatal(err)
	}
	m := Media{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}
	output, err := m.RenderEdit(ctx, source, dir, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	duration, _, _, err := m.info(ctx, output)
	if err != nil || duration < 7360 || duration > 7460 {
		t.Fatalf("实际成片时长 %d，错误 %v", duration, err)
	}
	// 从纯蓝底成片提取一帧，用浅色字幕像素定位文字中心。允许字体和编码产生的小幅偏差。
	pixels, err := command(ctx, "ffmpeg", "-nostdin", "-v", "error", "-ss", "4.2", "-i", output,
		"-frames:v", "1", "-threads", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
	const width, height = 320, 240
	if err != nil || len(pixels) != width*height*3 {
		t.Fatalf("无法读取字幕帧，字节数 %d，错误 %v", len(pixels), err)
	}
	left, top, right, bottom := width, height, 0, 0
	for i := 0; i < len(pixels); i += 3 {
		if pixels[i] > 160 && pixels[i+1] > 160 && pixels[i+2] > 160 {
			x, y := (i/3)%width, (i/3)/width
			left, top = min(left, x), min(top, y)
			right, bottom = max(right, x), max(bottom, y)
		}
	}
	if x, y := (left+right)/2, (top+bottom)/2; left > right || x < 78 || x > 102 || y < 72 || y > 96 {
		t.Fatalf("字幕未渲染在画面的 (28%%, 35%%)，像素边界为 (%d,%d) 至 (%d,%d)", left, top, right, bottom)
	}
}

// 用真正的 WAV 分块和模拟云端接口检查不依赖公开文件、只提交音频。
func TestTimedTranscriptHTTPContract(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("未安装 FFmpeg")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("未安装 FFprobe")
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/services/aigc/multimodal-generation/generation" || r.Header.Get("Authorization") != "Bearer mock-asr" {
			t.Error("转写请求地址或凭据错误")
		}
		var body struct {
			Model string
			Input struct {
				Messages []struct {
					Content []struct {
						InputAudio struct{ Data string } `json:"input_audio"`
					}
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "fun-asr-flash-2026-06-15" ||
			len(body.Input.Messages) != 1 || len(body.Input.Messages[0].Content) != 1 ||
			!strings.HasPrefix(body.Input.Messages[0].Content[0].InputAudio.Data, "data:audio/wav;base64,") {
			t.Error("请求未携带期望的 WAV Data URI")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":{"text":"第一句。","sentence":{"sentence_id":1,"sentence_end":true,"begin_time":250,"end_time":1500,"text":"第一句。"}}}`))
	}))
	defer mock.Close()
	dir := t.TempDir()
	source := filepath.Join(dir, "sample.wav")
	if _, err := command(context.Background(), "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=f=400:d=2", source); err != nil {
		t.Fatal(err)
	}
	m := Media{FFmpeg: "ffmpeg", FFprobe: "ffprobe", AI: &AI{Models: Models{ASR: Model{BaseURL: mock.URL + "/api/v1", Name: "fun-asr-flash-2026-06-15", Key: "mock-asr"}}, Client: mock.Client()}}
	tl, err := m.TimedTranscript(context.Background(), source, dir, nil)
	if err != nil || len(tl.Sentences) != 1 || tl.Sentences[0].Start != 250 || tl.Sentences[0].End != 1500 {
		t.Fatalf("时间轴错误 %+v: %v", tl, err)
	}
}

// 云端在长分片中可能重复给出从开头累计到当前的已完成转写。
func TestTimedCumulativeResponse(t *testing.T) {
	response := `data: {"output":{"text":"第一句。","sentence":{"sentence_id":1,"sentence_end":true,"begin_time":240,"end_time":1500,"text":"第一句。","words":[{"begin_time":240,"end_time":1500,"text":"第一句","punctuation":"。"}]}}}

data: {"output":{"text":"第一句。第二句。","sentence":{"sentence_id":2,"sentence_end":true,"begin_time":240,"end_time":3900,"text":"第一句。第二句。","words":[{"begin_time":240,"end_time":1500,"text":"第一句","punctuation":"。"},{"begin_time":2100,"end_time":3900,"text":"第二句","punctuation":"。"}]}}}
`
	out, err := parseTimed(strings.NewReader(response), true, 60000, 60000)
	if err != nil || len(out) != 2 || out[0].Start != 60240 || out[0].End != 61500 ||
		out[1].Start != 62100 || out[1].End != 63900 || out[1].Text != "第二句。" {
		t.Fatalf("累计推送未被恢复为两句：%+v，%v", out, err)
	}
	broken := strings.Replace(response, `"begin_time":2100`, `"begin_time":1100`, 1)
	if _, err := parseTimed(strings.NewReader(broken), true, 60000, 60000); err == nil {
		t.Fatal("误接收了重叠的词时间")
	}
}
