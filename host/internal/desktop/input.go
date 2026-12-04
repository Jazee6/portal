package desktop

// Button 是鼠标按键。
type Button int

const (
	ButtonLeft Button = iota + 1
	ButtonMiddle
	ButtonRight
	ButtonBack
	ButtonForward
)

func clamp01(v float64) float64 {
	switch {
	case v != v || v < 0: // NaN 也落到 0
		return 0
	case v > 1:
		return 1
	}
	return v
}

// Input 是平台的输入注入实现。除 Ready 外，方法只在一个 goroutine 上串行调用。
// 坐标是相对显示器 display 的归一化值 [0,1]，由实现换算成系统坐标（处理 HiDPI 缩放与多显示器排布）。
type Input interface {
	// Ready 报告当前能否注入（如 macOS 已授予辅助功能权限）。可在任意 goroutine 上调用。
	Ready() bool
	Move(display string, x, y float64)
	Button(display string, x, y float64, b Button, down bool)
	// Wheel 滚动，dx、dy 为像素，向右、向下为正。
	Wheel(display string, x, y, dx, dy float64)
	// MoveBy 相对移动（网页锁定了鼠标时）：作为系统的相对鼠标移动注入，捕获鼠标的游戏收到原始位移。
	MoveBy(dx, dy int)
	// ButtonHere、WheelHere 在光标当前位置按键、滚动，不移动光标（网页锁定了鼠标时）。
	ButtonHere(b Button, down bool)
	WheelHere(dx, dy float64)
	// Key 按下或松开一个物理键，code 为 KeyboardEvent.code；不认识的 code 被忽略。
	Key(code string, down, repeat bool)
	// Text 直接输入文本（输入法组合结果）。
	Text(s string)
	// ReleaseAll 松开所有按下的键和鼠标按键。
	ReleaseAll()
}
