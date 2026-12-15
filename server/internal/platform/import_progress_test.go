package platform

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"video-agent-platform/server/internal/video"
)

func TestImportEvents(t *testing.T) {
	// 进度一定要在处理结束前刷到连接；存储失败时不能因为已经发出 200 就返回成功。
	for _, failed := range []bool{false, true} {
		out := httptest.NewRecorder()
		handler := streamImport(func(w http.ResponseWriter, r *http.Request, report video.Reporter) error {
			report.Step("merge", 1, 2)
			if !out.Flushed || !strings.Contains(out.Body.String(), `"done":1`) {
				t.Fatal("合并进度未及时发出")
			}
			report.Step("save", 0, 0)
			if failed {
				return errors.New("模拟存储服务不可用")
			}
			return nil
		})
		handler(out, httptest.NewRequest(http.MethodPost, "/", nil))
		body := out.Body.String()
		if strings.Contains(body, `"stage":"complete"`) == failed || strings.Contains(body, `"stage":"error"`) != failed {
			t.Fatalf("错误的终止事件: %s", body)
		}
	}
}
