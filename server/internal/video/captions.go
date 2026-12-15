package video

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CaptionOffset 是字幕中心相对默认位置的画面百分比偏移，与像素分辨率无关。
type CaptionOffset struct {
	X int `json:"x"`
	Y int `json:"y"`
}

func (offset CaptionOffset) anchor() (int, int) {
	return 50 + offset.X, 88 + offset.Y
}

func assTime(ms int64) string {
	return fmt.Sprintf("%d:%02d:%02d.%02d", ms/3600000, ms/60000%60, ms/1000%60, ms/10%100)
}

func (m *Media) writeCaptions(ctx context.Context, dir string, plan EditPlan) error {
	output, err := command(ctx, m.FFprobe, "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream=width,height", "-of", "json", filepath.Join(dir, "keep-00000.mp4"))
	if err != nil {
		return err
	}
	var info struct{ Streams []struct{ Width, Height int } }
	if err := json.Unmarshal(output, &info); err != nil {
		return err
	}
	if len(info.Streams) != 1 || info.Streams[0].Width <= 0 || info.Streams[0].Height <= 0 {
		return fmt.Errorf("无法读取字幕画面的宽高")
	}
	const height = 720
	width := max(1, height*info.Streams[0].Width/info.Streams[0].Height)
	font := "Noto Sans CJK SC"
	if filepath.Separator == '\\' {
		font = "Microsoft YaHei"
	}
	// ASS 用画面百分比计算字幕中心。两侧留出相同的排版宽度，在靠近画面边缘时提前换行。
	x, y := plan.CaptionOffset.anchor()
	left, right := width*max(3, 2*x-97)/100, width*max(3, 103-2*x)/100
	var ass strings.Builder
	fmt.Fprintf(&ass, `[Script Info]
ScriptType: v4.00+
PlayResX: %d
PlayResY: %d
WrapStyle: 0
ScaledBorderAndShadow: yes

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,%s,36,&H00FFFFFF,&H00FFFFFF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,0,5,%d,%d,0,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
`, width, height, font, left, right)
	// 只允许程序写入 ASS 控制标记，识别文本里的括号、反斜杠和换行按普通文字处理。
	escape := strings.NewReplacer("\r", " ", "\n", " ", "{", "｛", "}", "｝", "\\", "＼")
	for _, caption := range plan.Captions {
		// ASS 以厘秒计时。极短字幕至少保留一个厘秒，防止起止时间截断成同一值。
		end := max(caption.End, caption.Start/10*10+10)
		fmt.Fprintf(&ass, "Dialogue: 0,%s,%s,Default,,0,0,0,,{\\pos(%d,%d)}%s\n",
			assTime(caption.Start), assTime(end), width*x/100, height*y/100, escape.Replace(caption.Text))
	}
	return os.WriteFile(filepath.Join(dir, "captions.ass"), []byte(ass.String()), 0600)
}
