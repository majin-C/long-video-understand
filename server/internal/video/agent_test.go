package video

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestAgentResumesFromReviewCheckpoint(t *testing.T) {
	// 第一次评审返回补证要求，模拟在该阶段持久化之后进程退出。
	// 恢复后只允许执行第二轮，且必须把第一轮评审反馈交给 Executor。
	var stages []string
	var mu sync.Mutex
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("模型请求不完整: %v", err)
			http.Error(w, "invalid input", http.StatusBadRequest)
			return
		}
		system, input := request.Messages[0].Content, request.Messages[1].Content
		mu.Lock()
		defer mu.Unlock()
		var result string
		switch {
		case strings.Contains(system, "Planner"):
			stages = append(stages, "plan")
			result = `{"tasks":["定位结论"]}`
		case strings.Contains(system, "Executor"):
			stages = append(stages, "execute")
			if len(stages) == 4 && !strings.Contains(input, "补齐时间戳") {
				t.Error("恢复时未向 Executor 传递评审反馈")
			}
			result = `{"title":"分析","conclusions":["结论"],"evidence":[{"timestampMs":12000,"source":"ASR","content":"证据"}]}`
		case strings.Contains(system, "Critic"):
			stages = append(stages, "critic")
			if len(stages) == 3 {
				result = `{"passed":false,"feedback":["补齐时间戳"]}`
			} else {
				result = `{"passed":true,"feedback":[]}`
			}
		default:
			t.Error("无法识别模型调用阶段")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{
			map[string]any{"message": map[string]string{"content": result}},
		}})
	}))
	defer mock.Close()

	// 规划、生成和评审只需访问总结服务。
	ai := &AI{Models: Models{Chat: Model{BaseURL: mock.URL}}, Client: mock.Client()}
	var checkpoint State
	stop := errors.New("模拟进程中断")
	segments := []Segment{{StartMS: 0, EndMS: 60000, ASR: "证据"}}
	ctx := context.Background()
	// 验证进度与真正执行的模型调用对应，断点恢复后不重复展示制定计划。
	var updates []Progress
	progress := func(p Progress) { updates = append(updates, p) }
	_, err := ai.Run(ctx, "理解视频", segments, nil, State{}, progress, func(state State) error {
		checkpoint = state
		if state.Rounds == 1 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("第一轮错误 = %v，期望中断", err)
	}
	report, err := ai.Run(ctx, "理解视频", segments, nil, checkpoint, progress, func(State) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []Progress{
		{Stage: "retrieve"}, {Stage: "plan"}, {Stage: "generate", Done: 1}, {Stage: "review", Done: 1},
		{Stage: "retrieve"}, {Stage: "generate", Done: 2}, {Stage: "review", Done: 2},
	}
	if !reflect.DeepEqual(updates, want) {
		t.Fatalf("恢复前后报告的阶段有误: %+v", updates)
	}
	if expected := []string{"plan", "execute", "critic", "execute", "critic"}; !reflect.DeepEqual(stages, expected) {
		t.Fatalf("模型调用顺序 = %v，期望 %v", stages, expected)
	}
	if !strings.Contains(report.Markdown(), "[00:12] ASR") {
		t.Fatalf("报告未保留证据时间戳: %s", report.Markdown())
	}
}

func TestRelevantUsesHybridScoreAndRestoresTimeline(t *testing.T) {
	// 向量最相似的片段与命中关键词的片段都要入选。
	// 输出按原始时间轴排列，避免模型收到乱序的原始证据。
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" {
			t.Errorf("请求路径 = %q，期望 /embeddings", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]}]}`))
	}))
	defer mock.Close()

	// 检索独立访问向量服务，不依赖总结或语音的地址。
	ai := &AI{Models: Models{Embedding: Model{BaseURL: mock.URL}}, Client: mock.Client()}
	vectors := [][]float64{{0, 1}, {1, 0}, {.4, .9}, {-1, 0}, {.9, .1}}
	segments := make([]Segment, len(vectors))
	chunks := make([]Chunk, len(vectors))
	for i, vector := range vectors {
		segments[i].StartMS = int64(i) * chunkMS
		segments[i].EndMS = int64(i+1) * chunkMS
		chunks[i] = Chunk{Start: i, End: i + 1, Vector: vector}
	}
	chunks[2].Keywords = []string{"重点"}
	chunks[4].Keywords = []string{"重点"}
	selected, err := ai.relevant(context.Background(), "视频的重点", segments, chunks)
	if err != nil {
		t.Fatal(err)
	}
	if expected := []Segment{segments[1], segments[2], segments[4]}; !reflect.DeepEqual(selected, expected) {
		t.Fatalf("命中的时间窗口 = %+v，期望 %+v", selected, expected)
	}
}
