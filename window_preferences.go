package main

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
	minWindowWidth  = 1080
	minWindowHeight = 640
)

type windowGeometry struct {
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximised bool `json:"maximised"`
}

type windowPreferences struct {
	path     string
	mu       sync.Mutex
	closing  bool
	geometry windowGeometry
}

func loadWindowPreferences(path string) *windowPreferences {
	geometry := windowGeometry{Width: 1360, Height: 880, Maximised: true}
	if data, err := os.ReadFile(path); err == nil {
		var saved windowGeometry
		if json.Unmarshal(data, &saved) == nil &&
			saved.Width >= minWindowWidth && saved.Height >= minWindowHeight &&
			saved.Width <= 32768 && saved.Height <= 32768 {
			geometry = saved
		}
	}
	return &windowPreferences{path: path, geometry: geometry}
}

// track 保留普通窗口尺寸，供下次以最大化状态启动后恢复使用。
func (p *windowPreferences) track(ctx context.Context) {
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

func (p *windowPreferences) beforeClose(ctx context.Context) bool {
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

func (p *windowPreferences) capture(ctx context.Context) {
	width, height, maximised := currentWindowGeometry(ctx)
	if maximised {
		p.geometry.Maximised = true
	} else if width >= minWindowWidth && height >= minWindowHeight {
		p.geometry = windowGeometry{Width: width, Height: height}
	}
}

func (p *windowPreferences) save() error {
	file, err := os.CreateTemp(filepath.Dir(p.path), ".window-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(p.geometry)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), p.path)
}
