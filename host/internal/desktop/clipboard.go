package desktop

// MaxClip 是一次剪贴板内容（文本的 UTF-8 字节加 PNG）的上限。
const MaxClip = 16 << 20

// Clip 是剪贴板内容：文本、PNG 图片，或两者都有。
type Clip struct {
	Text string
	PNG  []byte
}

// Empty 报告既没有文本也没有图片（如剪贴板里只有文件）。
func (c Clip) Empty() bool { return c.Text == "" && len(c.PNG) == 0 }

// Size 是文本与图片的总字节数。
func (c Clip) Size() int { return len(c.Text) + len(c.PNG) }

// Fit 在超过 MaxClip 时先去掉图片，文本仍超过时整个丢弃。
func (c Clip) Fit() Clip {
	if c.Size() > MaxClip {
		c.PNG = nil
	}
	if c.Size() > MaxClip {
		c.Text = ""
	}
	return c
}

// Clipboard 是系统剪贴板。方法只在一个 goroutine 上串行调用。
type Clipboard interface {
	// ChangeCount 返回变更计数，内容每变化一次增加。只读计数，不读内容。
	ChangeCount() int64
	// Read 读取当前的文本与图片（其他格式的图片转为 PNG），并返回读取时的变更计数。
	Read() (Clip, int64, error)
	// Write 替换剪贴板内容，返回写入后的变更计数。
	Write(c Clip) (int64, error)
}
