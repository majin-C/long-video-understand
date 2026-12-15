package video

// Progress 只表示当前阶段的实际工作量。下载按字节计，ASR、OCR 和索引按各自的处理单元计。
// Total 为零表示总量未知，例如 FFmpeg 正在切片或模型尚未返回，前端不推算百分比。
type Progress struct {
	Stage string `json:"stage"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Speed int64  `json:"speed,omitempty"`
}

// Reporter 属于单次请求或队列任务。媒体服务本身由不同视频共享，不能在其上保存进度。
type Reporter func(Progress)

func (report Reporter) Step(stage string, done, total int) {
	// 同步追问不创建后台任务，因此无需发布进度。
	if report != nil {
		report(Progress{Stage: stage, Done: int64(done), Total: int64(total)})
	}
}
