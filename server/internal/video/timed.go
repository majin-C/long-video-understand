package video

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type Interval struct {
	Start int64 `json:"startMs"`
	End   int64 `json:"endMs"`
}
type Sentence struct {
	ID int `json:"id"`
	Interval
	Text string `json:"text"`
}
type Timeline struct {
	Duration  int64      `json:"durationMs"`
	Sentences []Sentence `json:"sentences"`
	Silence   []Interval `json:"silence"`
}

// 云端以短帧估算边界。末字可能比实际分片多几十毫秒，发布前限到真实长度。
const asrFrameToleranceMS int64 = 100

var ErrTimedASR = errors.New("平台转写暂不可用或未返回有效句级时间戳")

// 词级时间提供实际的句子切点。累积事件的起点通常仍为整段语音的起点。
type asrWord struct {
	Start       *int64 `json:"begin_time"`
	End         *int64 `json:"end_time"`
	Text        string `json:"text"`
	Punctuation string `json:"punctuation"`
}

type asrSentence struct {
	ID    int       `json:"sentence_id"`
	Final bool      `json:"sentence_end"`
	Start *int64    `json:"begin_time"`
	End   *int64    `json:"end_time"`
	Text  string    `json:"text"`
	Words []asrWord `json:"words"`
}
type asrEvent struct {
	Output struct {
		Text     string      `json:"text"`
		Sentence asrSentence `json:"sentence"`
	} `json:"output"`
	Code string `json:"code"`
}

// parseTimed 只吸收已稳定的最终句子，短音频也可能收到普通 JSON。
func parseTimed(r io.Reader, stream bool, offset, length int64) ([]Sentence, error) {
	var replies []asrEvent
	if stream {
		scanner := bufio.NewScanner(io.LimitReader(r, 8<<20))
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			raw, ok := strings.CutPrefix(scanner.Text(), "data:")
			if !ok || strings.TrimSpace(raw) == "[DONE]" {
				continue
			}
			var event asrEvent
			if err := json.Unmarshal([]byte(raw), &event); err != nil {
				return nil, ErrTimedASR
			}
			replies = append(replies, event)
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
	} else {
		var event asrEvent
		if err := json.NewDecoder(io.LimitReader(r, 8<<20)).Decode(&event); err != nil {
			return nil, ErrTimedASR
		}
		replies = append(replies, event)
	}
	seen := make(map[int]asrSentence)
	finals := make([]asrSentence, 0)
	lastText := ""
	for _, event := range replies {
		if event.Code != "" {
			return nil, fmt.Errorf("%w（云端返回错误）", ErrTimedASR)
		}
		if event.Output.Text != "" {
			lastText = strings.TrimSpace(event.Output.Text)
		}
		s := event.Output.Sentence
		if !s.Final || strings.TrimSpace(s.Text) == "" {
			continue
		}
		if s.Start == nil || s.End == nil {
			return nil, fmt.Errorf("%w（分句缺少起止时间）", ErrTimedASR)
		}
		if *s.Start < 0 || *s.End <= *s.Start || *s.Start >= length || *s.End > length+asrFrameToleranceMS {
			return nil, fmt.Errorf("%w（分句 %d–%d ms 超出分片 %d ms）", ErrTimedASR, *s.Start, *s.End, length)
		}
		limit := min(*s.End, length)
		s.End = &limit
		if old, ok := seen[s.ID]; ok {
			if old.Text == s.Text && *old.Start == *s.Start && *old.End == *s.End {
				continue
			}
			return nil, fmt.Errorf("%w（重复句子内容不一致）", ErrTimedASR)
		}
		seen[s.ID] = s

		// SSE 可能推送包含历史内容的新快照。只在起点一致、文本覆盖此前结果
		// 且结束时间单调时更新。真正独立的句子继续按原来的方式追加。
		if n := len(finals); n > 0 && *s.Start < *finals[n-1].End {
			first := finals[0]
			var previous strings.Builder
			for _, done := range finals {
				previous.WriteString(done.Text)
			}
			if *s.Start != *first.Start || *s.End < *finals[n-1].End ||
				!strings.HasPrefix(spokenText(s.Text), spokenText(previous.String())) {
				return nil, fmt.Errorf("%w（识别区间异常重叠）", ErrTimedASR)
			}
			if len(s.Words) == 0 {
				return nil, fmt.Errorf("%w（累计结果缺少可定位的字词时间）", ErrTimedASR)
			}
			finals = append(finals[:0], s)
			continue
		}
		finals = append(finals, s)
	}

	var joined strings.Builder
	out := make([]Sentence, 0)
	for _, s := range finals {
		joined.WriteString(s.Text)
		part, err := sentenceRanges(s, offset)
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	// 对照识别全文，拒绝把有文字但缺少最终时间的数据发布为可剪辑结果。
	if len(replies) == 0 || (lastText != "" && spokenText(lastText) != spokenText(joined.String())) {
		return nil, fmt.Errorf("%w（识别全文与已完成分句不完整）", ErrTimedASR)
	}
	return out, nil
}

func spokenText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return r
	}, s)
}

// 按词后的句末标点分组。只使用云端提供的真实词边界，不按字数分摊时长。
func sentenceRanges(s asrSentence, offset int64) ([]Sentence, error) {
	if len(s.Words) == 0 {
		return []Sentence{{Interval: Interval{offset + *s.Start, offset + *s.End}, Text: strings.TrimSpace(s.Text)}}, nil
	}
	var out []Sentence
	var line, whole strings.Builder
	begin, end := *s.Start, *s.Start
	flush := func() {
		if label := strings.TrimSpace(line.String()); label != "" {
			out = append(out, Sentence{Interval: Interval{offset + begin, offset + end}, Text: label})
		}
		line.Reset()
	}
	for _, w := range s.Words {
		if w.Start == nil || w.End == nil || *w.Start < end || *w.Start >= *s.End || *w.End <= *w.Start || *w.End > *s.End+asrFrameToleranceMS {
			return nil, fmt.Errorf("%w（词级时间未按顺序落在句子区间）", ErrTimedASR)
		}
		if line.Len() == 0 {
			begin = *w.Start
		}
		end = min(*w.End, *s.End)
		label := w.Text
		if w.Punctuation != "" && !strings.HasSuffix(strings.TrimSpace(label), w.Punctuation) {
			label += w.Punctuation
		}
		line.WriteString(label)
		whole.WriteString(label)
		if strings.ContainsAny(lastRune(label), "。！？!?；;.") {
			flush()
		}
	}
	flush()
	if len(out) == 0 || spokenText(whole.String()) != spokenText(s.Text) {
		return nil, fmt.Errorf("%w（词级文本没有覆盖识别结果）", ErrTimedASR)
	}
	// 单句仍使用服务提供的句级边界与原文，保留标点和大小写。
	if len(out) == 1 {
		out[0] = Sentence{Interval: Interval{offset + *s.Start, offset + *s.End}, Text: strings.TrimSpace(s.Text)}
	}
	return out, nil
}

func (a *AI) timedChunk(ctx context.Context, path string, offset, length int64) ([]Sentence, error) {
	audio, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(audio) > 6<<20 {
		return nil, ErrTimedASR
	}
	payload, err := json.Marshal(map[string]any{
		"model": a.ASR.Name,
		"input": map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "input_audio", "input_audio": map[string]string{"data": "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(audio)},
		}}}}},
		"parameters": map[string]string{"format": "wav", "sample_rate": "16000"},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ASR.BaseURL+"/services/aigc/multimodal-generation/generation", bytes.NewReader(payload))
	if err != nil {
		return nil, ErrTimedASR
	}
	req.Header.Set("Authorization", "Bearer "+a.ASR.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DashScope-SSE", "enable")
	resp, err := a.Client.Do(req)
	if err != nil {
		return nil, ErrTimedASR
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w（HTTP %d）", ErrTimedASR, resp.StatusCode)
	}
	return parseTimed(resp.Body, strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream"), offset, length)
}

func (a *AI) TimedReady() bool {
	return a.ASR.Key != "" && strings.HasPrefix(a.ASR.Name, "fun-asr-flash") && strings.HasSuffix(a.ASR.BaseURL, "/api/v1")
}

var silenceMark = regexp.MustCompile(`silence_(start|end): ([0-9.]+)`)

// TimedTranscript 使用 WAV 分片和 FFmpeg 实际起止时间，避免用分片编号推算音频位置。
// aresample 将音轨对齐到媒体时间轴，缺口补静音，保留音轨起点的偏移。
func (m *Media) TimedTranscript(ctx context.Context, path, dir string, report Reporter) (Timeline, error) {
	duration, audio, _, err := m.info(ctx, path)
	if err != nil {
		return Timeline{}, err
	}
	if !audio {
		return Timeline{}, errors.New("视频没有音轨")
	}
	if !m.AI.TimedReady() {
		return Timeline{}, ErrTimedASR
	}
	csvPath := filepath.Join(dir, "audio-windows.csv")
	_, err = command(ctx, m.FFmpeg, "-nostdin", "-y", "-v", "error", "-copyts", "-start_at_zero", "-i", path, "-map", "0:a:0",
		"-vn", "-af", "aresample=16000:async=1:first_pts=0", "-ac", "1", "-c:a", "pcm_s16le", "-f", "segment",
		"-segment_time", "60", "-segment_list", csvPath, "-segment_list_type", "csv", "-reset_timestamps", "1", filepath.Join(dir, "speech-%05d.wav"))
	if err != nil {
		return Timeline{}, err
	}
	table, err := os.Open(csvPath)
	if err != nil {
		return Timeline{}, err
	}
	defer table.Close()
	rows, err := csv.NewReader(table).ReadAll()
	if err != nil {
		return Timeline{}, err
	}
	timeline := Timeline{Duration: duration, Sentences: []Sentence{}, Silence: []Interval{}}
	report.Step("asr", 0, len(rows))
	for i, row := range rows {
		if len(row) != 3 {
			return Timeline{}, ErrTimedASR
		}
		start, e1 := strconv.ParseFloat(row[1], 64)
		end, e2 := strconv.ParseFloat(row[2], 64)
		if e1 != nil || e2 != nil || math.IsNaN(start) || math.IsNaN(end) || start < 0 || end <= start {
			return Timeline{}, ErrTimedASR
		}
		offset := int64(math.Round(start * 1000))
		length := min(duration-offset, int64(math.Ceil((end-start)*1000)))
		if length <= 0 {
			continue
		}
		sentences, err := m.AI.timedChunk(ctx, filepath.Join(dir, filepath.Base(row[0])), offset, length)
		if err != nil {
			return Timeline{}, fmt.Errorf("转写第 %d 个音频片段: %w", i+1, err)
		}
		for j, s := range sentences {
			if n := len(timeline.Sentences); n > 0 {
				previous := &timeline.Sentences[n-1]
				if previous.End > s.Start {
					return Timeline{}, ErrTimedASR
				}
				// 只合并跨块且紧邻边界的未结束句，保留服务端提供的原始时间。
				if j == 0 && previous.End <= offset && offset-previous.End <= 350 && s.Start-offset <= 350 &&
					!strings.ContainsAny(lastRune(previous.Text), "。！？!?；;.") {
					previous.Text += " " + s.Text
					previous.End = s.End
					continue
				}
			}
			s.ID = len(timeline.Sentences) + 1
			timeline.Sentences = append(timeline.Sentences, s)
		}
		report.Step("asr", i+1, len(rows))
	}
	if len(timeline.Sentences) == 0 {
		return Timeline{}, errors.New("未识别到有时间戳的语音")
	}
	// 较短的检测阈值用于生成候选，最终是否删除由编辑器的最短停顿设置决定。
	log, err := silenceLog(ctx, m.FFmpeg, path)
	if err != nil {
		return Timeline{}, err
	}
	var start int64
	for _, hit := range silenceMark.FindAllStringSubmatch(log, -1) {
		seconds, _ := strconv.ParseFloat(hit[2], 64)
		ms := max(0, min(duration, int64(math.Round(seconds*1000))))
		if hit[1] == "start" {
			start = ms
		} else if ms > start {
			timeline.Silence = append(timeline.Silence, Interval{start, ms})
		}
	}
	return timeline, nil
}
func lastRune(s string) string {
	var last rune
	for _, r := range strings.TrimSpace(s) {
		last = r
	}
	return string(last)
}
