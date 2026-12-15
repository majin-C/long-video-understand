package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"video-agent-platform/server/internal/video"
)

// 读取和保存都只返回公开字段。API Key 只在用户主动更新时随 PUT 请求提交。
type modelSettings struct {
	Mode    string `json:"mode"`
	BaseURL string `json:"baseURL"`
	Name    string `json:"name"`
	HasKey  bool   `json:"hasKey"`
}

type modelInput struct {
	Mode    string `json:"mode"`
	BaseURL string `json:"baseURL"`
	Name    string `json:"name"`
	APIKey  string `json:"apiKey"`
}

// 服务端会在根地址后拼接各能力的路径。拒绝附带凭据或查询参数的 URL，
// 防止其中的密钥被当作公开的模型配置返回给页面或写入任务消息。
func modelURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#\\") || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("%w，请输入不含账号、查询参数和片段的 HTTP(S) API 地址", errInvalid)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%w，API 地址端口无效", errInvalid)
		}
		// 对齐浏览器 URL.origin 的默认端口规则，避免 https://host:443 被误判为切换服务。
		if (u.Scheme == "http" && n == 80) || (u.Scheme == "https" && n == 443) {
			u.Host = strings.TrimSuffix(u.Host, ":"+port)
		}
	}
	for _, path := range []string{"/chat/completions", "/embeddings", "/audio/transcriptions"} {
		if strings.HasSuffix(strings.TrimRight(u.Path, "/"), path) {
			return nil, fmt.Errorf("%w，请填写 API 根地址，去掉末尾的 %s", errInvalid, path)
		}
	}
	return u, nil
}

// 拒绝可能改变请求结构的空白和控制字符，型号按服务商提供的名称填写。
func validateModel(model video.Model) (*url.URL, error) {
	for _, value := range []string{model.BaseURL, model.Name, model.Key} {
		if strings.ContainsAny(value, "'\u2018\u2019\u201a\u201b\u2028\u2029") ||
			strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
			return nil, fmt.Errorf("%w，模型设置不能包含空白、控制字符或单引号", errInvalid)
		}
	}
	if len(model.BaseURL) > 2048 || len(model.Key) > 4096 {
		return nil, fmt.Errorf("%w，API 地址或密钥过长", errInvalid)
	}
	if model.Name == "" || len(model.Name) > 256 {
		return nil, fmt.Errorf("%w，请填写有效的模型名称", errInvalid)
	}
	return modelURL(model.BaseURL)
}

// 只允许同一类模型在同一来源复用自己的密钥。换地址时前端校验仅作提示，
// 最终以本次持锁读取的配置为准，避免并发保存时把旧密钥发给其他服务。
func (input modelInput) apply(previous video.Model) (video.Model, error) {
	next := video.Model{BaseURL: strings.TrimRight(strings.TrimSpace(input.BaseURL), "/"), Name: strings.TrimSpace(input.Name), Key: strings.TrimSpace(input.APIKey)}
	target, err := validateModel(next)
	if err != nil {
		return video.Model{}, err
	}
	if next.Key == "" {
		current, err := modelURL(previous.BaseURL)
		if err != nil || current.Scheme != target.Scheme || !strings.EqualFold(current.Host, target.Host) {
			return video.Model{}, fmt.Errorf("%w，协议、域名或端口发生变化，请填写新服务的 API Key", errInvalid)
		}
		next.Key = previous.Key
	}
	return next, nil
}

// 启动时读取上一次保存的文件，缺少的字段沿用启动配置。复用 HTTP 连接池，
// 禁用自动重定向，避免模型内容或认证信息被转交给用户未指定的服务。
func (a *App) loadModels() error {
	file, err := readModelEnv(a.envFile)
	if err != nil {
		return err
	}
	ai := video.AI{Models: video.Models{
		Chat:      file.load("AI_CHAT", a.config.Models.Chat),
		ASR:       file.load("AI_ASR", a.config.Models.ASR),
		Embedding: file.load("AI_EMBEDDING", a.config.Models.Embedding),
	}, Client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, model := range []video.Model{ai.Chat, ai.ASR, ai.Embedding} {
		if _, err := validateModel(model); err != nil {
			return err
		}
	}
	a.ai = ai
	return nil
}

// 平台模型只在启动时加载，设置接口不修改后端文件。
func (a *App) currentAI() video.AI { return a.ai }

func (a *App) personalChat(ctx context.Context, id int64) (video.Model, bool, error) {
	var model video.Model
	var secret string
	err := a.db.QueryRowContext(ctx, "SELECT base_url,model_name,secret FROM user_model_settings WHERE user_id=?", id).Scan(&model.BaseURL, &model.Name, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		return a.ai.Chat, false, nil
	}
	if err != nil {
		return model, false, err
	}
	// 旧的二进制凭据不能作为 HTTP 密钥使用，需重新输入。
	if strings.IndexFunc(secret, func(r rune) bool { return r < 33 || r > 126 }) == -1 {
		model.Key = secret
	}
	return model, true, nil
}

func modelView(model video.Model, custom bool) map[string]modelSettings {
	result := modelSettings{Mode: "platform", Name: model.Name, HasKey: model.Key != ""}
	if custom {
		result.Mode = "custom"
		result.BaseURL = model.BaseURL
	}
	return map[string]modelSettings{"chat": result}
}

func (a *App) models(_ http.ResponseWriter, r *http.Request) (any, error) {
	model, custom, err := a.personalChat(r.Context(), accountID(r.Context()))
	if err != nil {
		return nil, err
	}
	return modelView(model, custom), nil
}

func (a *App) saveModels(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Chat modelInput `json:"chat"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return nil, err
	}
	id := accountID(r.Context())
	var result any
	err := a.locked(r.Context(), fmt.Sprintf("settings:chat:%d", id), func(ctx context.Context) error {
		if input.Chat.Mode == "platform" {
			if input.Chat.BaseURL != "" || input.Chat.Name != "" || input.Chat.APIKey != "" {
				return errInvalid
			}
			_, err := a.db.ExecContext(ctx, "DELETE FROM user_model_settings WHERE user_id=?", id)
			result = modelView(a.ai.Chat, false)
			return err
		}
		if input.Chat.Mode != "custom" {
			return errInvalid
		}
		previous, custom, err := a.personalChat(ctx, id)
		if err != nil {
			return err
		}
		if !custom {
			previous = video.Model{}
		}
		model, err := input.Chat.apply(previous)
		if err != nil {
			return err
		}
		if model.Key == "" {
			return fmt.Errorf("%w，请填写个人总结密钥", errInvalid)
		}
		if err := validatePersonalURL(ctx, model.BaseURL); err != nil {
			return err
		}
		// 按登录账号直接保存。设置接口只返回密钥状态。
		_, err = a.db.ExecContext(ctx, "INSERT INTO user_model_settings(user_id,base_url,model_name,secret) VALUES(?,?,?,?) ON DUPLICATE KEY UPDATE base_url=?,model_name=?,secret=?",
			id, model.BaseURL, model.Name, model.Key, model.BaseURL, model.Name, model.Key)
		result = modelView(model, true)
		return err
	})
	return result, err
}

// 限制 JSON 大小，并拒绝未知字段和串联的第二段 JSON。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if mediaType != "application/json" || decoder.Decode(dst) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return errInvalid
	}
	return nil
}
