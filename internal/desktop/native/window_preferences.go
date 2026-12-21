package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	MinWindowWidth  = 1080
	MinWindowHeight = 640
)

type WindowGeometry struct {
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximised bool `json:"maximised"`
}

type WindowPreferences struct {
	path     string
	mu       sync.Mutex
	closing  bool
	Geometry WindowGeometry
}

func LoadWindowPreferences(path string) *WindowPreferences {
	geometry := WindowGeometry{Width: 1360, Height: 880, Maximised: true}
	if data, err := os.ReadFile(path); err == nil {
		var saved WindowGeometry
		if json.Unmarshal(data, &saved) == nil &&
			saved.Width >= MinWindowWidth && saved.Height >= MinWindowHeight &&
			saved.Width <= 32768 && saved.Height <= 32768 {
			geometry = saved
		}
	}
	return &WindowPreferences{path: path, Geometry: geometry}
}

// Track 保留普通窗口尺寸，供下次以最大化状态启动后恢复使用。
func (p *WindowPreferences) Track(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for range ticker.C {
		p.mu.Lock()
		if p.closing {
			p.mu.Unlock()
			return
		}
		p.capture(ctx)
		p.mu.Unlock()
	}
}

func (p *WindowPreferences) BeforeClose(ctx context.Context) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return false
	}
	p.closing = true
	p.capture(ctx)
	if err := p.save(); err != nil {
		fmt.Fprintf(os.Stderr, "Could not save window preferences: %v\n", err)
	}
	return false
}

func (p *WindowPreferences) capture(ctx context.Context) {
	width, height, maximised := currentWindowGeometry(ctx)
	if maximised {
		p.Geometry.Maximised = true
	} else if width >= MinWindowWidth && height >= MinWindowHeight {
		p.Geometry = WindowGeometry{Width: width, Height: height}
	}
}

func (p *WindowPreferences) save() error {
	file, err := os.CreateTemp(filepath.Dir(p.path), ".window-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(p.Geometry)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), p.path)
}
