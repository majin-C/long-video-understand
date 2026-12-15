package video

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

const segmentMS = int64(60_000)

// Segment 以同一个时间窗口关联语音转写与关键帧文字。
type Segment struct {
	StartMS int64    `json:"startMs"`
	EndMS   int64    `json:"endMs"`
	ASR     string   `json:"asr"`
	OCR     []string `json:"ocr,omitempty"`
	Frames  []string `json:"frames,omitempty"`
}

type Media struct {
	FFmpeg, FFprobe, OCR, YTDLP string
	AI                          *AI
}

type frame struct {
	millis     int64
	name, text string
}

var framePTS = regexp.MustCompile(`pts_time:([0-9]+(?:\.[0-9]+)?)`)

func command(ctx context.Context, binary string, args ...string) ([]byte, error) {
	// 用参数数组直接调用程序，统一依赖上层上下文回收超时进程。
	output, err := exec.CommandContext(ctx, binary, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("%s 执行失败: %w", filepath.Base(binary), err)
	}
	return output, nil
}

// Info 读取总时长及媒体流类型，纯视觉视频也能获得独立的 OCR 时间轴。
func (m *Media) info(ctx context.Context, path string) (millis int64, audio, visual bool, err error) {
	output, err := command(ctx, m.FFprobe, "-v", "error", "-show_entries", "format=duration:stream=codec_type", "-of", "json", path)
	if err != nil {
		return 0, false, false, err
	}
	var info struct {
		Format  struct{ Duration string }
		Streams []struct {
			Type string `json:"codec_type"`
		}
	}
	if err := json.Unmarshal(output, &info); err != nil {
		return 0, false, false, err
	}
	duration, err := strconv.ParseFloat(info.Format.Duration, 64)
	if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 {
		return 0, false, false, fmt.Errorf("无法读取媒体时长")
	}
	for _, stream := range info.Streams {
		audio = audio || stream.Type == "audio"
		visual = visual || stream.Type == "video"
	}
	return int64(math.Ceil(duration * 1000)), audio, visual, nil
}

func (m *Media) frames(ctx context.Context, path, work string, report Reporter) ([]frame, error) {
	report.Step("ocr", 0, 0)
	// FFmpeg 将 showinfo 写入 stderr。保留首帧，覆盖无切镜头的 PPT 视频。
	extract := exec.CommandContext(ctx, m.FFmpeg, "-nostdin", "-y", "-i", path, "-an",
		"-vf", `select=eq(n\,0)+gt(scene\,0.35),showinfo`, "-fps_mode", "vfr",
		filepath.Join(work, "frame_%06d.jpg"))
	log, err := extract.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("抽取关键帧失败: %w", err)
	}
	times := framePTS.FindAllSubmatch(log, -1)
	files, err := filepath.Glob(filepath.Join(work, "frame_*.jpg"))
	if err != nil {
		return nil, err
	}
	if len(times) != len(files) {
		return nil, fmt.Errorf("关键帧和时间戳数量不一致")
	}
	frames := make([]frame, 0, len(files))
	report.Step("ocr", 0, len(files))
	for i, file := range files {
		seconds, err := strconv.ParseFloat(string(times[i][1]), 64)
		if err != nil {
			return nil, err
		}
		text, err := command(ctx, m.OCR, file, "stdout", "-l", "chi_sim+eng")
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame{int64(seconds * 1000), filepath.Base(file), strings.TrimSpace(string(text))})
		report.Step("ocr", i+1, len(files))
	}
	return frames, nil
}

// Build 并行准备语音和画面证据。按实际媒体总时长生成窗口，
// 最后一段使用真实结束时间，纯视觉内容也有自己的时间窗口。
func (m *Media) Build(ctx context.Context, path, work string, timeline Timeline, report Reporter) ([]Segment, error) {
	duration, _, hasVideo, err := m.info(ctx, path)
	if err != nil {
		return nil, err
	}
	var frames []frame
	group, ctx := errgroup.WithContext(ctx)
	if hasVideo {
		group.Go(func() error {
			var err error
			frames, err = m.frames(ctx, path, work, report)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	segments := make([]Segment, (duration-1)/segmentMS+1)
	for i := range segments {
		start := int64(i) * segmentMS
		segments[i] = Segment{StartMS: start, EndMS: min(start+segmentMS, duration)}
	}
	// 分钟索引只引用已完成转写，不重新发送音频。
	for _, sentence := range timeline.Sentences {
		i := sentence.Start / segmentMS
		if i < int64(len(segments)) {
			if segments[i].ASR != "" {
				segments[i].ASR += " "
			}
			segments[i].ASR += sentence.Text
		}
	}
	for _, f := range frames {
		index := f.millis / segmentMS
		if index < int64(len(segments)) {
			segments[index].Frames = append(segments[index].Frames, f.name)
			if f.text != "" {
				segments[index].OCR = append(segments[index].OCR, f.text)
			}
		}
	}
	return segments, nil
}

func (m *Media) Audio(ctx context.Context, path, output string) error {
	_, err := command(ctx, m.FFmpeg, "-nostdin", "-y", "-i", path, "-map", "0:a:0",
		"-vn", "-c:a", "libmp3lame", "-q:a", "2", output)
	return err
}

// Download 始终写入单独的工作目录，由请求结束时回收。
func (m *Media) Download(ctx context.Context, address, output string, report Reporter) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	// yt-dlp 的 --ffmpeg-location 接受实际路径，命令名需要先在 PATH 上解析。
	ffmpeg, err := exec.LookPath(m.FFmpeg)
	if err != nil {
		return fmt.Errorf("无法定位 FFmpeg: %w", err)
	}
	// 只解析指定模板的机器可读行。视频、音频可能分两次下载，分别计算各自的字节进度。
	// 不转发下载器原始输出，避免泄露带签名的下载地址或本地工作目录。
	cmd := exec.CommandContext(ctx, m.YTDLP, "--ignore-config", "--no-playlist", "--recode-video", "mp4",
		"--quiet", "--progress", "--newline", "--no-colors", "--progress-delta", "0.3",
		"--progress-template", "download:bytes|%(info.vcodec)s|%(info.acodec)s|%(progress.downloaded_bytes)d|%(progress.total_bytes)d|%(progress.speed)d",
		"--progress-template", "postprocess:post|%(progress.postprocessor)s",
		"--ffmpeg-location", ffmpeg, "-o", output, "--", address)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if update, ok := downloadProgress(lines.Text()); ok {
			report(update)
		}
	}
	if lines.Err() != nil {
		// 读取异常时先取消进程，再等待资源释放，防止子进程阻塞在无人读取的管道上。
		cancel()
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("视频下载或合并失败: %w", err)
	}
	if err := lines.Err(); err != nil {
		return err
	}
	_, err = os.Stat(output)
	return err
}

func downloadProgress(line string) (Progress, bool) {
	fields := strings.Split(strings.TrimSpace(line), "|")
	if len(fields) == 2 && fields[0] == "post" && (fields[1] == "Merger" || fields[1] == "VideoConvertor") {
		return Progress{Stage: "convert"}, true
	}
	if len(fields) != 6 || fields[0] != "bytes" {
		return Progress{}, false
	}
	stage := "download"
	if fields[1] == "none" {
		stage = "audio"
	} else if fields[2] == "none" {
		stage = "video"
	}
	// 直播或分段流经常缺少总字节数。保留已收到的字节，不使用估计大小计算百分比。
	done, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || done < 0 {
		return Progress{}, false
	}
	total, _ := strconv.ParseInt(fields[4], 10, 64)
	speed, _ := strconv.ParseInt(fields[5], 10, 64)
	return Progress{Stage: stage, Done: done, Total: max(0, total), Speed: max(0, speed)}, true
}
