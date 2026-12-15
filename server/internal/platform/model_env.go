package platform

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"video-agent-platform/server/internal/video"
)

// 文件可能还包含其他环境变量、注释和空行。仅识别三类模型的单行单引号赋值，
// 不启动 PowerShell，也不对已有文件或用户输入进行变量插值和命令求值。
var modelAssignment = regexp.MustCompile(`(?i)^\s*\$env:(AI_(?:CHAT|ASR|EMBEDDING)_(?:BASE_URL|MODEL|API_KEY))\s*=(.*)$`)
var modelLiteral = regexp.MustCompile(`^\s*'([^']*)'\s*(?:#.*)?$`)

// 记录原始行号，保存时只替换表单可编辑的六个值。
type envItem struct {
	value string
	line  int
}

type modelEnv struct {
	lines        []string
	values       map[string]envItem
	bom, newline string
}

func readModelEnv(path string) (modelEnv, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return modelEnv{}, err
	}
	// 还原原有编码标记和换行风格，避免一次保存改动其他配置行。
	file := modelEnv{values: make(map[string]envItem), newline: "\n"}
	body := string(data)
	if strings.HasPrefix(body, "\uFEFF") {
		file.bom = "\uFEFF"
		body = strings.TrimPrefix(body, file.bom)
	}
	if strings.Contains(body, "\r\n") {
		file.newline = "\r\n"
	}
	if body != "" {
		file.lines = strings.Split(strings.TrimSuffix(body, file.newline), file.newline)
	}
	for i, line := range file.lines {
		match := modelAssignment.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		key := strings.ToUpper(match[1])
		literal := modelLiteral.FindStringSubmatch(match[2])
		_, duplicate := file.values[key]
		if literal == nil || duplicate {
			// 错误只提示变量名称，避免含有密钥的原始行进入日志。
			return modelEnv{}, fmt.Errorf("%s 必须在 .local-env.ps1 中使用唯一的单引号赋值", key)
		}
		file.values[key] = envItem{value: literal[1], line: i}
	}
	return file, nil
}

// 每个前缀只读取自己的三项。文件覆盖启动环境变量，绝不借用其他模型的密钥。
func (file modelEnv) load(prefix string, model video.Model) video.Model {
	if field, ok := file.values[prefix+"_BASE_URL"]; ok {
		model.BaseURL = field.value
	}
	if field, ok := file.values[prefix+"_MODEL"]; ok {
		model.Name = field.value
	}
	if field, ok := file.values[prefix+"_API_KEY"]; ok {
		model.Key = field.value
	}
	model.BaseURL = strings.TrimRight(model.BaseURL, "/")
	return model
}
