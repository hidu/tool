package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo/audio"
	_ "github.com/egoist/mygo/audio/mp3"
)

const (
	pidFileName   = "go-audioplayer.pid"
	checkInterval = 100 * time.Millisecond
)

var errReplaced = errors.New("replaced by another process")

// Instance 单实例管理
type Instance struct {
	path string
	pid  int
}

// PIDFile 获取固定 PID 文件路径
func PIDFile() string {
	return filepath.Join(os.TempDir(), pidFileName)
}

// StartInstance 启动单实例机制
func StartInstance() (*Instance, error) {
	path := PIDFile()
	pid := os.Getpid()

	// 写入当前进程 PID，覆盖之前的 PID
	data := []byte(strconv.Itoa(pid))

	if err := os.WriteFile(path, data, 0600); err != nil {
		return nil, err
	}

	return &Instance{
		path: path,
		pid:  pid,
	}, nil
}

// Replaced 检查当前进程是否被新进程替换
func (i *Instance) Replaced() bool {
	if i == nil {
		return false
	}

	data, err := os.ReadFile(i.path)
	if err != nil {
		// 文件不存在或读取失败，认为实例已失效
		return true
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return true
	}

	return pid != i.pid
}

// NewPlayer 创建播放器
func NewPlayer(path string, volume float64, loop bool) (*audio.Player, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	p, err := audio.OpenStream(f)
	if err != nil {
		f.Close()
		return nil, err
	}

	p.SetVolume(volume)
	p.SetLoop(loop)

	return p, nil
}

// PlayFor 播放指定时长
func PlayFor(ctx context.Context, p *audio.Player, duration time.Duration, instance *Instance) error {
	p.Play()

	var timer <-chan time.Time

	if duration > 0 {
		t := time.NewTimer(duration)
		defer t.Stop()
		timer = t.C
	}

	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			p.Stop()
			return ctx.Err()

		case <-timer:
			p.Stop()
			return nil

		case <-ticker.C:
			// 检查 PID 文件
			if instance != nil && instance.Replaced() {
				p.Stop()
				return errReplaced
			}

			// 检查播放状态
			if !p.Playing() {
				return nil
			}
		}
	}
}

// Run 执行播放
func Run(file string, duration time.Duration, volume float64, loop bool, single bool) error {
	var instance *Instance

	if single {
		var err error
		instance, err = StartInstance()
		if err != nil {
			return fmt.Errorf("创建 PID 文件失败: %w", err)
		}
	}

	player, err := NewPlayer(file, volume, loop)
	if err != nil {
		return err
	}
	defer player.Close()

	fmt.Println("文件:", file)
	fmt.Println("总时长:", player.Duration())
	fmt.Println("播放时长:", duration)
	fmt.Println("音量:", volume)
	fmt.Println("循环:", loop)
	fmt.Println("单实例:", single)

	if instance != nil {
		fmt.Println("PID:", instance.pid)
		fmt.Println("PID 文件:", instance.path)
	}

	ctx, cancel := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer cancel()

	fmt.Println("开始播放...")

	err = PlayFor(ctx, player, duration, instance)

	if errors.Is(err, errReplaced) {
		fmt.Println("检测到新进程，当前播放器退出")
		return nil
	}

	if errors.Is(err, context.Canceled) {
		fmt.Println("收到退出信号")
		return nil
	}

	if err != nil {
		return err
	}

	fmt.Println("播放结束")
	return nil
}

func main() {
	file := flag.String("file", "alert.mp3", "MP3 文件路径")
	duration := flag.Duration("duration", 0, "播放时长，0 表示播放完整音频")
	volume := flag.Float64("volume", 1.0, "音量，范围 0.0 ~ 1.0")
	loop := flag.Bool("loop", false, "是否循环播放")
	single := flag.Bool("single", false, "是否启用单实例机制")

	flag.Parse()

	if *volume < 0 || *volume > 1 {
		fmt.Fprintln(os.Stderr, "音量必须在 0.0 ~ 1.0 之间")
		os.Exit(1)
	}

	if *duration < 0 {
		fmt.Fprintln(os.Stderr, "播放时长不能小于 0")
		os.Exit(1)
	}

	if strings.TrimSpace(*file) == "" {
		fmt.Fprintln(os.Stderr, "MP3 文件路径不能为空")
		os.Exit(1)
	}

	if err := Run(*file, *duration, *volume, *loop, *single); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}
