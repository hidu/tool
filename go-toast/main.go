package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/gofrs/flock"
)

const (
	appName = "go-toast"

	margin      = 10
	shadowSpace = 4

	minWindowWidth = 280
	maxWindowWidth = 420

	layoutInterval = 250 * time.Millisecond
	staleTimeout   = 5 * time.Second
)

type ScreenArea struct {
	X      int
	Y      int
	Width  int
	Height int
}

type ToastInstance struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"created_at"`
	Heartbeat int64  `json:"heartbeat"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
}

type Position struct {
	X int
	Y int
}

type Registry struct {
	file     string
	lockFile string
}

func NewRegistry() *Registry {
	dir := filepath.Join(os.TempDir(), appName)
	_ = os.MkdirAll(dir, 0755)

	return &Registry{
		file:     filepath.Join(dir, "layout.json"),
		lockFile: filepath.Join(dir, "layout.lock"),
	}
}

func (r *Registry) withLock(fn func(map[string]ToastInstance) error) error {
	lock := flock.New(r.lockFile)

	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Unlock()

	items := make(map[string]ToastInstance)

	data, err := os.ReadFile(r.file)
	if err == nil {
		if len(data) > 0 {
			if err := json.Unmarshal(data, &items); err != nil {
				return fmt.Errorf("读取布局文件失败: %w", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if items == nil {
		items = make(map[string]ToastInstance)
	}

	if err := fn(items); err != nil {
		return err
	}

	data, err = json.Marshal(items)
	if err != nil {
		return err
	}

	tmp := r.file + ".tmp"

	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}

	return os.Rename(tmp, r.file)
}

func (r *Registry) Register(item ToastInstance) error {
	return r.withLock(func(items map[string]ToastInstance) error {
		now := time.Now().UnixNano()

		for id, v := range items {
			if now-v.Heartbeat > int64(staleTimeout) {
				delete(items, id)
			}
		}

		item.Heartbeat = now
		items[item.ID] = item

		return nil
	})
}

func (r *Registry) Remove(id string) error {
	return r.withLock(func(items map[string]ToastInstance) error {
		delete(items, id)
		return nil
	})
}

func (r *Registry) Layout(id string, screen ScreenArea) (map[string]Position, error) {
	result := make(map[string]Position)

	err := r.withLock(func(items map[string]ToastInstance) error {
		now := time.Now().UnixNano()

		for key, item := range items {
			if now-item.Heartbeat > int64(staleTimeout) {
				delete(items, key)
			}
		}

		current, ok := items[id]
		if !ok {
			return nil
		}

		current.Heartbeat = now
		items[id] = current

		list := make([]ToastInstance, 0, len(items))
		for _, item := range items {
			list = append(list, item)
		}

		sort.Slice(list, func(i, j int) bool {
			if list[i].CreatedAt == list[j].CreatedAt {
				return list[i].ID < list[j].ID
			}
			return list[i].CreatedAt < list[j].CreatedAt
		})

		right := screen.X + screen.Width
		bottom := screen.Y + screen.Height
		usedHeight := 0

		for _, item := range list {
			x := right - margin - item.Width
			y := bottom - margin - usedHeight - item.Height

			result[item.ID] = Position{X: x, Y: y}
			usedHeight += item.Height + 10
		}

		return nil
	})

	return result, err
}

// ---------- ID ----------

func newID() string {
	b := make([]byte, 8)

	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}

	return hex.EncodeToString(b)
}

// ---------- 文本测量 ----------

func runeWidth(r rune) float64 {
	switch {
	case r == '\t':
		return 28
	case r >= 0x1F000:
		return 18
	case unicode.Is(unicode.Han, r):
		return 14
	case unicode.Is(unicode.Hangul, r):
		return 14
	case unicode.Is(unicode.Hiragana, r):
		return 14
	case unicode.Is(unicode.Katakana, r):
		return 14
	case r > 127:
		return 14
	default:
		return 7.5
	}
}

// 返回字符串最长的未换行行宽。
func maxLineWidth(s string) float64 {
	var (
		width float64
		max   float64
	)

	for _, r := range s {
		if r == '\n' {
			if width > max {
				max = width
			}
			width = 0
			continue
		}

		width += runeWidth(r)
	}

	if width > max {
		max = width
	}

	return max
}

// 按给定宽度估算自动换行后的行数。
func wrappedLines(s string, maxWidth float64) int {
	if maxWidth <= 0 {
		maxWidth = 1
	}

	lines := 1
	width := float64(0)

	for _, r := range s {
		if r == '\n' {
			lines++
			width = 0
			continue
		}

		w := runeWidth(r)

		if width > 0 && width+w > maxWidth {
			lines++
			width = w
		} else {
			width += w
		}
	}

	return lines
}

// 计算 Toast 尺寸。
// 高度超过 maxHeight 时，内容区域将通过 Scroll 滚动。
func calculateSize(title string, message string, screen ScreenArea) (int, int) {
	// 窗口宽度随内容变化，但限制最大宽度。
	longest := maxLineWidth(title)
	if w := maxLineWidth(message); w > longest {
		longest = w
	}

	// 窗口宽度包括：
	// 左右阴影 16 + 卡片左右 padding 28 + 内容宽度。
	width := int(longest + 52)

	if width < minWindowWidth {
		width = minWindowWidth
	}
	if width > maxWindowWidth {
		width = maxWindowWidth
	}

	// 估算真正可用的文字宽度。
	contentWidth := float64(width - 52)

	titleLines := wrappedLines(title, contentWidth)
	messageLines := wrappedLines(message, contentWidth)

	// 窗口高度：
	// 阴影区域 16
	// 卡片上下 padding 28
	// 顶部关闭按钮区域 28
	// 内容间距 8
	// 标题每行约 22
	// 消息每行约 20
	height := 16 + 28 + 28 + 8 + titleLines*22 + messageLines*20

	// 最大高度为工作区的 1/3。
	maxHeight := screen.Height / 3

	if maxHeight < 120 {
		maxHeight = 120
	}

	if height > maxHeight {
		height = maxHeight
	}

	return width, height
}

// ---------- Toast ----------

type ToastApp struct {
	id      string
	title   string
	message string
	alive   time.Duration

	width  int
	height int

	registry *Registry
	screen   ScreenArea

	window *mygo.Window

	hovered atomic.Bool
	closed  atomic.Bool

	closeOnce sync.Once
}

// 关闭 Toast 并退出当前进程。
// App.Quit 会关闭窗口并结束 MyGo 事件循环。
func (a *ToastApp) close() {
	a.closeOnce.Do(func() {
		a.closed.Store(true)

		// 先清理共享布局记录。
		_ = a.registry.Remove(a.id)

		// 关闭整个应用，而不只是关闭窗口。
		mygo.App.Quit()
	})
}

func (a *ToastApp) onClosed() {
	a.closed.Store(true)
	_ = a.registry.Remove(a.id)
}

var currentTheme = getTheme("normal")

// ---------- UI ----------

func (a *ToastApp) view(c *ui.Context) {
	c.Root().Background(ui.Transparent)

	ui.Column(c).
		Fill().
		Padding(shadowSpace).
		Children(func() {
			panel := ui.Column(c).
				Fill().
				Padding(4).
				Gap(4).
				Radius(10).
				Background(ui.Hex(currentTheme.Background)).
				Border(1, ui.Hex(currentTheme.Border)).
				Shadow(0, 4, 18, 0, ui.RGBA(0, 0, 0, float32(currentTheme.Shadow)))

			a.hovered.Store(panel.Hovered())

			panel.Children(func() {
				// 顶部：标题 + 关闭按钮，固定不滚动。
				ui.Row(c).
					FillWidth().
					AlignItems(ui.Center).
					Gap(4).
					Children(func() {
						ui.Text(c, a.title).
							Grow(1).
							FontSize(15).
							Bold().
							TextColor(ui.Hex(currentTheme.TitleColor))

						if ui.Button(c, "×").
							TextColor(ui.Hex(currentTheme.CloseTextColor)).
							Background(ui.Hex(currentTheme.CloseBackground)).
							Clicked() {
							a.close()
						}
					})

				// 下方：只有消息正文滚动。
				ui.Scroll(c).
					Grow(1).
					KeepScrollbars(true).
					Children(func() {
						ui.Column(c).
							FillWidth().
							Children(func() {
								ui.Text(c, a.message).
									FontSize(14).
									TextColor(ui.Hex(currentTheme.MessageColor))
							})
					})
			})
		})
}

// ---------- 布局 ----------

func (a *ToastApp) startLayout() {
	go func() {
		ticker := time.NewTicker(layoutInterval)
		defer ticker.Stop()

		for {
			if a.closed.Load() {
				return
			}

			positions, err := a.registry.Layout(a.id, a.screen)

			if err == nil {
				if pos, ok := positions[a.id]; ok {
					if a.window != nil && !a.closed.Load() {
						a.window.SetPosition(pos.X, pos.Y)
					}
				}
			}

			select {
			case <-ticker.C:
			}
		}
	}()
}

// ---------- 倒计时 ----------

func (a *ToastApp) startTimer() {
	// alive=0 表示永久显示。
	if a.alive <= 0 {
		return
	}

	go func() {
		remaining := a.alive
		last := time.Now()

		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()

		for range ticker.C {
			if a.closed.Load() {
				return
			}

			now := time.Now()
			elapsed := now.Sub(last)
			last = now

			// 鼠标悬停期间暂停倒计时。
			if !a.hovered.Load() {
				remaining -= elapsed
			}

			if remaining <= 0 {
				a.close()
				return
			}
		}
	}()
}

// ---------- 创建窗口 ----------

func (a *ToastApp) createWindow() {
	a.width, a.height = calculateSize(
		a.title,
		a.message,
		a.screen,
	)

	a.window = mygo.NewWindow(mygo.WindowOptions{
		Title:  appName,
		X:      a.screen.X + a.screen.Width - a.width - margin,
		Y:      a.screen.Y + a.screen.Height - a.height - margin,
		Width:  a.width,
		Height: a.height,

		Frameless:         true,
		Transparent:       true,
		AlwaysOnTop:       true,
		SkipTaskbar:       true,
		DisableResize:     true,
		DisableMove:       true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableClose:      true,
		DisableFullScreen: true,
		DisableShadow:     true,

		Content: ui.View(a.view),
	})

	a.window.OnClosed(func() {
		a.onClosed()
	})

	// 立即计算一次位置，之后定时维护。
	a.startLayout()
	a.startTimer()
}

// ---------- 启动 ----------

func run(title, message string, alive time.Duration) error {
	message = strings.ReplaceAll(message, `\n`, "\n")
	registry := NewRegistry()

	a := &ToastApp{
		id:       newID(),
		title:    title,
		message:  message,
		alive:    alive,
		registry: registry,
	}

	mygo.App.SetName(appName)

	// 必须在 WhenReady 中获取显示器。
	mygo.App.WhenReady(func() {
		display := mygo.Screen.PrimaryDisplay()
		area := display.WorkArea

		a.screen = ScreenArea{
			X:      area.X,
			Y:      area.Y,
			Width:  area.Width,
			Height: area.Height,
		}

		// 计算窗口尺寸。
		a.width, a.height = calculateSize(
			a.title,
			a.message,
			a.screen,
		)

		item := ToastInstance{
			ID:        a.id,
			CreatedAt: time.Now().UnixNano(),
			Heartbeat: time.Now().UnixNano(),
			Width:     a.width,
			Height:    a.height,
		}

		if err := registry.Register(item); err != nil {
			log.Printf("注册 Toast 失败: %v", err)
		}

		a.createWindow()
	})

	// Run 返回时，清理布局记录。
	err := mygo.App.Run()
	_ = registry.Remove(a.id)

	return err
}

func main() {
	title := flag.String("title", "通知", "通知标题")
	message := flag.String("msg", "", "通知消息")
	alive := flag.Duration("alive", 5*time.Second, "显示时间，例如 5s；0 表示永久显示")
	var names []string
	for k := range maps.Keys(themes) {
		names = append(names, k)
	}
	th := flag.String("theme", "normal", "主题，可选值为:"+strings.Join(names, ","))

	flag.Parse()

	if strings.TrimSpace(*title) == "" {
		log.Fatal("title 不能为空")
	}
	currentTheme = getTheme(*th)

	if strings.TrimSpace(*message) == "" {
		log.Fatal("msg 不能为空")
	}

	if *alive < 0 {
		log.Fatal("alive 不能小于 0")
	}

	if err := run(*title, *message, *alive); err != nil {
		log.Fatal(err)
	}
}

type Theme struct {
	Name string

	// 卡片
	Background string

	Border string
	Shadow float64

	// 标题
	TitleColor string

	// 消息
	MessageColor string

	// 关闭按钮
	CloseTextColor string

	CloseBackground string
}

var normalTheme = Theme{
	Name:            "正常",
	Background:      "#ffffff",
	Border:          "#e5e7eb",
	Shadow:          0.16,
	TitleColor:      "#111827",
	MessageColor:    "#4b5563",
	CloseTextColor:  "#6b7280",
	CloseBackground: "#e5e7eb",
}

var themes = map[string]Theme{
	"normal": normalTheme,
	"error": {
		Name:            "异常",
		Background:      "#ffdad8",
		Border:          "#fa8d8e",
		Shadow:          0.16,
		TitleColor:      "#991b1b",
		MessageColor:    "#b61e35",
		CloseTextColor:  "#ffdad8",
		CloseBackground: "#b91c1c",
	},
	"warning": {
		Name:            "警告",
		Background:      "#fff6d3",
		Border:          "#ffe16b",
		Shadow:          0.16,
		TitleColor:      "#92400e",
		MessageColor:    "#ba912b",
		CloseTextColor:  "#fef4d1",
		CloseBackground: "#be9735",
	},
	"success": {
		Name:            "成功",
		Background:      "#cff1dd",
		Border:          "#bbf7d0",
		Shadow:          0.16,
		TitleColor:      "#166534",
		MessageColor:    "#008c45",
		CloseTextColor:  "#ccefdb",
		CloseBackground: "#34a56b",
	},
}

func getTheme(name string) Theme {
	t, ok := themes[name]
	if ok {
		return t
	}
	return normalTheme
}
