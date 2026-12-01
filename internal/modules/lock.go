package modules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Odysseia-Works/Odysseia-bot-of/internal/core"
)

// Locks 是这个进程占着的模块锁。进程退出时操作系统会自动释放。
type Locks struct{ files []*os.File }

func (l *Locks) Release() {
	for _, f := range l.files {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	l.files = nil
}

// Acquire 在 dir 里给每个模块占一把锁（文件锁，同一台机器上的进程之间有效）。
// 有任何一个被别的进程占着，就全部放掉并报错，写明被哪个进程占着。
func Acquire(dir, instance string, mods []core.Module) (*Locks, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("建锁目录 %s 失败：%w", dir, err)
	}
	l := &Locks{}
	for _, m := range mods {
		if AlwaysOn[m.Name()] {
			continue
		}
		path := filepath.Join(dir, m.Name()+".lock")
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			l.Release()
			return nil, fmt.Errorf("打开锁文件 %s 失败：%w", path, err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			owner, _ := os.ReadFile(path)
			_ = f.Close()
			l.Release()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				who := strings.TrimSpace(string(owner))
				if who == "" {
					who = "另一个进程"
				}
				return nil, fmt.Errorf("模块 %s 已经由 %s 负责，同一个模块不能两个进程同时跑。请检查两边配置的 modules", m.Name(), who)
			}
			return nil, fmt.Errorf("给模块 %s 加锁失败：%w", m.Name(), err)
		}
		_ = f.Truncate(0)
		_, _ = f.WriteAt([]byte(fmt.Sprintf("实例 %s（进程 %d）\n", instance, os.Getpid())), 0)
		l.files = append(l.files, f)
	}
	return l, nil
}
