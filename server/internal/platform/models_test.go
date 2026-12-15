package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"video-agent-platform/server/internal/video"
)

// API 响应和队列消息不携带个人模型密钥。
func TestModelCredentialIsolation(t *testing.T) {
	ai := video.Model{Name: "test", BaseURL: "https://example.com/v1", Key: "test-secret"}
	view, _ := json.Marshal(modelView(ai, true))
	payload, _ := json.Marshal(task{OwnerID: 7, Models: video.Models{Chat: ai}})
	if strings.Contains(string(view), "test-secret") || strings.Contains(string(payload), "example.com") {
		t.Fatal("响应或队列泄露配置")
	}
}

func TestModelSettingsRejectOverrides(t *testing.T) {
	for _, body := range []string{`{"chat":{"mode":"platform"},"asr":{}}`, `{"chat":{"mode":"platform"},"embedding":{}}`} {
		req := httptest.NewRequest(http.MethodPut, "/models", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if _, err := (&App{}).saveModels(httptest.NewRecorder(), req); err == nil {
			t.Fatal("接受了平台配置字段")
		}
	}
	for _, address := range []string{"https://127.0.0.1", "https://10.0.0.1", "https://[::1]", "http://example.com"} {
		if err := validatePersonalURL(context.Background(), address); err == nil {
			t.Fatal("接受了受限地址")
		}
	}
}

func TestAnonymousRequests(t *testing.T) {
	app := &App{}
	for _, path := range []string{"/models", "/media/list?userId=2", "/debug/download?id=3"} {
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
}
