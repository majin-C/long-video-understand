package video

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
)

const chunkMS = int64(5 * 60_000)
const maxRounds = 2

type Chunk struct {
	Summary    string    `json:"summary"`
	Keywords   []string  `json:"keywords"`
	Vector     []float64 `json:"vector"`
	Start, End int       // 指向原始时间窗口的下标区间，索引只存摘要和向量。
}

type Plan struct {
	Tasks []string `json:"tasks"`
}

type Evidence struct {
	TimestampMS int64  `json:"timestampMs"`
	Source      string `json:"source"`
	Content     string `json:"content"`
}

type Report struct {
	Title       string     `json:"title"`
	Conclusions []string   `json:"conclusions"`
	Evidence    []Evidence `json:"evidence"`
	Suggestions []string   `json:"suggestions"`
}

type Review struct {
	Passed   bool     `json:"passed"`
	Feedback []string `json:"feedback"`
}

// State 保留已完成的计划和评审轮次。恢复时从下一个尚未完成的步骤开始。
type State struct {
	Plan   Plan
	Report Report
	Review Review
	Rounds int
}

func Transcript(segments []Segment) string {
	lines := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment.ASR != "" {
			lines = append(lines, segment.ASR)
		}
	}
	return strings.Join(lines, "\n")
}

// Index 为长视频生成仅与视频有关的检索索引。用户换问题时可以复用它。
func (a *AI) Index(ctx context.Context, segments []Segment, progress Reporter) ([]Chunk, error) {
	chunks := make([]Chunk, 0)
	if len(segments) == 0 || segments[len(segments)-1].EndMS <= chunkMS {
		return chunks, nil
	}
	// 媒体时间轴连续，每五分钟一块。摘要与向量全部入内存后才记为完成一块。
	total := int((segments[len(segments)-1].EndMS-1)/chunkMS + 1)
	progress.Step("index", 0, total)
	for start := 0; start < len(segments); {
		end := start + 1
		window := segments[start].StartMS / chunkMS
		for end < len(segments) && segments[end].StartMS/chunkMS == window {
			end++
		}
		chunk := Chunk{Start: start, End: end}
		err := a.JSON(ctx, "总结这段视频，保留重要 OCR 信息。字段为 summary（200 字以内）和 keywords（字符串数组）", segments[start:end], &chunk)
		if err != nil {
			return nil, err
		}
		// 范围由程序维护，模型只负责摘要和关键词。
		chunk.Start, chunk.End = start, end
		chunk.Vector, err = a.Embed(ctx, chunk.Summary+"\n"+strings.Join(chunk.Keywords, " "))
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
		progress.Step("index", len(chunks), total)
		start = end
	}
	return chunks, nil
}

func cosine(query, vector []float64) float64 {
	if len(query) != len(vector) {
		return 0
	}
	var dot, first, second float64
	for i, value := range query {
		dot += value * vector[i]
		first += value * value
		second += vector[i] * vector[i]
	}
	if first == 0 || second == 0 {
		return 0
	}
	return dot / math.Sqrt(first*second)
}

// relevant 按混合分数选前三块，再按时间顺序还原原始证据供模型引用。
func (a *AI) relevant(ctx context.Context, goal string, segments []Segment, chunks []Chunk) ([]Segment, error) {
	if len(chunks) <= 3 {
		return segments, nil
	}
	query, err := a.Embed(ctx, goal)
	if err != nil {
		return nil, err
	}
	type scored struct {
		chunk Chunk
		score float64
	}
	ranks := make([]scored, 0, len(chunks))
	for _, chunk := range chunks {
		var hits float64
		for _, word := range chunk.Keywords {
			if word != "" && strings.Contains(strings.ToLower(goal), strings.ToLower(word)) {
				hits++
			}
		}
		keywordScore := hits / float64(max(1, len(chunk.Keywords)))
		ranks = append(ranks, scored{chunk, .7*cosine(query, chunk.Vector) + .3*keywordScore})
	}
	slices.SortStableFunc(ranks, func(a, b scored) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})
	selected := ranks[:3]
	slices.SortFunc(selected, func(a, b scored) int { return a.chunk.Start - b.chunk.Start })
	var evidence []Segment
	for _, ranked := range selected {
		evidence = append(evidence, segments[ranked.chunk.Start:ranked.chunk.End]...)
	}
	return evidence, nil
}

// Run 执行有限轮次的 Agent 流程。保存计划和每轮校验结果后，
// 队列重试可以复用已经成功的阶段。
func (a *AI) Run(ctx context.Context, goal string, segments []Segment, chunks []Chunk, state State, progress Reporter, save func(State) error) (Report, error) {
	if state.Review.Passed || state.Rounds >= maxRounds {
		return state.Report, nil
	}
	// 只报告实际执行的步骤。命中检查点时跳过已有计划，复审轮次也不冒充总进度。
	progress.Step("retrieve", 0, 0)
	evidence, err := a.relevant(ctx, goal, segments, chunks)
	if err != nil {
		return Report{}, err
	}
	input := map[string]any{"goal": goal, "segments": evidence}
	if len(state.Plan.Tasks) == 0 {
		progress.Step("plan", 0, 0)
		if err := a.JSON(ctx, "你是 Planner。根据用户目标和视频证据规划 3 至 5 项任务，返回 tasks 字符串数组", input, &state.Plan); err != nil {
			return Report{}, err
		}
		if len(state.Plan.Tasks) == 0 {
			return Report{}, fmt.Errorf("Planner 未返回任务")
		}
		if err := save(state); err != nil {
			return Report{}, err
		}
	}
	input["plan"] = state.Plan
	for state.Rounds < maxRounds && !state.Review.Passed {
		progress.Step("generate", state.Rounds+1, 0)
		input["previousReview"] = state.Review
		var report Report
		err := a.JSON(ctx, "你是 Executor。用视频证据完成计划并修正上轮指出的问题。返回 title、conclusions、evidence、suggestions。evidence 的项包含 timestampMs、source（ASR 或 OCR）和 content", input, &report)
		if err != nil {
			return Report{}, err
		}
		if strings.TrimSpace(report.Title) == "" {
			return Report{}, fmt.Errorf("Executor 未返回分析标题")
		}
		var review Review
		progress.Step("review", state.Rounds+1, 0)
		input["draft"] = report
		err = a.JSON(ctx, "你是 Critic。检查任务覆盖、时间戳证据和结果结构。返回 passed 布尔值和 feedback 字符串数组", input, &review)
		delete(input, "draft")
		if err != nil {
			return Report{}, err
		}
		state.Report, state.Review, state.Rounds = report, review, state.Rounds+1
		if err := save(state); err != nil {
			return Report{}, err
		}
	}
	return state.Report, nil
}

func (r Report) Markdown() string {
	var output strings.Builder
	// Vue 渲染报告自身的 Markdown 结构，把模型字段作为普通文本显示。
	literal := strings.NewReplacer("\\", "\\\\", "&", "&amp;", "<", "&lt;", ">", "&gt;",
		"[", "\\[", "]", "\\]", "`", "\\`", "\r", " ", "\n", " ")
	fmt.Fprintf(&output, "## %s\n\n## 核心结论\n", literal.Replace(r.Title))
	for _, conclusion := range r.Conclusions {
		fmt.Fprintf(&output, "- %s\n", literal.Replace(conclusion))
	}
	output.WriteString("\n## 视频证据\n")
	for _, item := range r.Evidence {
		s := item.TimestampMS / 1000
		fmt.Fprintf(&output, "- [%02d:%02d] %s：%s\n", s/60, s%60,
			literal.Replace(item.Source), literal.Replace(item.Content))
	}
	output.WriteString("\n## 建议\n")
	for _, suggestion := range r.Suggestions {
		fmt.Fprintf(&output, "- %s\n", literal.Replace(suggestion))
	}
	return output.String()
}
