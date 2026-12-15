package video

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type Draft struct {
	Deleted       []int         `json:"deleted"`
	Compress      bool          `json:"compress"`
	MinPause      int64         `json:"minPauseMs"`
	Excluded      []int         `json:"excluded"`
	CaptionOffset CaptionOffset `json:"captionOffset"`
}
type EditPlan struct {
	Keep          []Interval    `json:"keep"`
	Captions      []Sentence    `json:"captions"`
	Pauses        []Interval    `json:"pauses"`
	Duration      int64         `json:"durationMs"`
	CaptionOffset CaptionOffset `json:"captionOffset"`
}

// PlanEdit 在原片坐标合并删除区间，然后计算唯一的剪后时间轴。
func PlanEdit(t Timeline, d Draft) (EditPlan, error) {
	p := EditPlan{Keep: []Interval{}, Captions: []Sentence{}, Pauses: []Interval{}, CaptionOffset: d.CaptionOffset}
	x, y := d.CaptionOffset.anchor()
	if x < 15 || x > 85 || y < 12 || y > 95 {
		return p, fmt.Errorf("字幕位置超出可拖动范围")
	}
	if d.MinPause < 500 || d.MinPause > 60000 {
		return p, fmt.Errorf("停顿阈值须在 0.5 至 60 秒之间")
	}
	deleted := make(map[int]bool)
	for _, id := range d.Deleted {
		if id < 1 || id > len(t.Sentences) || t.Sentences[id-1].ID != id {
			return p, fmt.Errorf("句子编号无效")
		}
		deleted[id] = true
	}
	var cuts []Interval
	for i, s := range t.Sentences {
		if deleted[s.ID] {
			cuts = append(cuts, s.Interval)
		}
		if i == 0 {
			continue
		}
		previous := t.Sentences[i-1]
		for _, silence := range t.Silence {
			start, end := max(previous.End, silence.Start), min(s.Start, silence.End)
			if end-start >= d.MinPause {
				p.Pauses = append(p.Pauses, Interval{start + 200, end - 200})
			}
		}
	}
	excluded := make(map[int]bool)
	for _, i := range d.Excluded {
		if i < 0 || i >= len(p.Pauses) {
			return p, fmt.Errorf("停顿编号无效")
		}
		excluded[i] = true
	}
	if d.Compress {
		for i, pause := range p.Pauses {
			if !excluded[i] {
				cuts = append(cuts, pause)
			}
		}
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i].Start < cuts[j].Start })
	var cursor int64
	for _, cut := range cuts {
		if cut.Start > cursor {
			p.Keep = append(p.Keep, Interval{cursor, cut.Start})
		}
		cursor = max(cursor, cut.End)
	}
	if cursor < t.Duration {
		p.Keep = append(p.Keep, Interval{cursor, t.Duration})
	}
	var j int
	var offset int64
	for _, clip := range p.Keep {
		for j < len(t.Sentences) && t.Sentences[j].Start < clip.End {
			s := t.Sentences[j]
			if !deleted[s.ID] && s.Start >= clip.Start && s.End <= clip.End {
				s.Start += offset - clip.Start
				s.End += offset - clip.Start
				p.Captions = append(p.Captions, s)
			}
			j++
		}
		offset += clip.End - clip.Start
	}
	p.Duration = offset
	return p, nil
}

func silenceLog(ctx context.Context, ffmpeg, path string) (string, error) {
	out, err := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-i", path, "-map", "0:a:0",
		"-af", "silencedetect=n=-35dB:d=0.45", "-vn", "-f", "null", "-").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("检测静音失败: %w", err)
	}
	return string(out), nil
}

// RenderEdit 每次只裁剪一个片段，避免长视频生成超长滤镜命令。
// 成片按全局剪后时间轴一次性烧录字幕，源文件始终保持只读。
func (m *Media) RenderEdit(ctx context.Context, source, dir string, plan EditPlan, progress func(int)) (string, error) {
	if len(plan.Keep) == 0 || len(plan.Captions) == 0 {
		return "", fmt.Errorf("没有可导出的带字幕片段")
	}
	invoke := func(args ...string) error {
		p := exec.CommandContext(ctx, m.FFmpeg, append([]string{"-nostdin", "-v", "error", "-y", "-filter_threads", "1"}, args...)...)
		p.Dir = dir
		if _, err := p.Output(); err != nil {
			return fmt.Errorf("FFmpeg 渲染失败: %w", err)
		}
		return nil
	}
	var list strings.Builder
	var processed int64
	for i, clip := range plan.Keep {
		name := fmt.Sprintf("keep-%05d.mp4", i)
		if err := invoke("-ss", fmt.Sprintf("%.3f", float64(clip.Start)/1000), "-i", source,
			"-t", fmt.Sprintf("%.3f", float64(clip.End-clip.Start)/1000), "-map", "0:v:0", "-map", "0:a:0",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-vf", "pad=ceil(iw/2)*2:ceil(ih/2)*2", "-c:a", "aac",
			"-threads", "2", name); err != nil {
			return "", err
		}
		processed += clip.End - clip.Start
		fmt.Fprintf(&list, "file '%s'\n", name)
		if progress != nil {
			progress(int(processed * 85 / plan.Duration))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "kept.txt"), []byte(list.String()), 0600); err != nil {
		return "", err
	}
	// 使用首个保留片段的实际宽高比，沿用 FFmpeg 自动旋转和补齐后的画面坐标。
	if err := m.writeCaptions(ctx, dir, plan); err != nil {
		return "", err
	}
	if err := invoke("-f", "concat", "-safe", "1", "-i", "kept.txt", "-vf", "subtitles=captions.ass",
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-threads", "2", "-c:a", "aac", "-movflags", "+faststart", "captioned.mp4"); err != nil {
		return "", err
	}
	output := filepath.Join(dir, "captioned.mp4")
	duration, audio, visual, err := m.info(ctx, output)
	if err != nil || !audio || !visual || duration < 1 {
		return "", fmt.Errorf("成片音视频校验失败")
	}
	if progress != nil {
		progress(98)
	}
	return output, nil
}
