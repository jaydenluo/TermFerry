// Package inspectionnotify keeps inspection targets, samples and commands out
// of OS notifications. Only an opaque event UUID and fixed text cross the boundary.
package inspectionnotify

import (
	"slices"
	"sync"

	"github.com/google/uuid"
)

const (
	allowed     = "allowed"
	denied      = "denied"
	prompt      = "prompt"
	unavailable = "unavailable"
	limited     = "limited"
)

type message struct {
	id, title, body string
}

func notification(id, kind string) (message, bool) {
	if !validID(id) {
		return message{}, false
	}
	title := ""
	switch kind {
	case "alarm":
		title = "巡检异常"
	case "unavailable":
		title = "巡检采样中断"
	case "data_resumed":
		title = "巡检采样已恢复"
	case "recovered":
		title = "巡检已恢复"
	case "repair_failed":
		title = "巡检修复失败"
	default:
		return message{}, false
	}
	return message{id, "TermFerry · " + title, "点击查看应用内的巡检记录。"}, true
}

func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.Version() == 4 && u.String() == id
}

type driver interface {
	permission() string
	request()
	send(message) bool
	close()
}

type Status struct {
	Permission string `json:"permission"`
	EventID    string `json:"eventId"`
	Sequence   uint64 `json:"sequence"`
}

type Center struct {
	mu       sync.Mutex
	platform driver
	changed  func()
	clicked  func()
	status   Status
	recent   []string
	queue    chan message
	stop     chan struct{}
	done     chan struct{}
}

func New() *Center {
	c := &Center{queue: make(chan message, 300), stop: make(chan struct{}), done: make(chan struct{})}
	c.platform = newPlatform(c)
	go c.run()
	return c
}

// Bind connects the desktop once its runtime is available. The webview reads
// any earlier activation from Status on mount, even if it missed the event.
func (c *Center) Bind(changed, clicked func()) {
	c.mu.Lock()
	c.changed, c.clicked = changed, clicked
	c.mu.Unlock()
}

func (c *Center) notifyChange() {
	c.mu.Lock()
	changed := c.changed
	c.mu.Unlock()
	if changed != nil {
		changed()
	}
}

func (c *Center) run() {
	defer close(c.done)
	defer c.platform.close()
	for {
		select {
		case <-c.stop:
			return
		case m := <-c.queue:
			if c.platform.permission() == allowed {
				c.result(c.platform.send(m))
			}
		}
	}
}

// Post never waits for the OS on the sampling or repair path. Bound dedup
// to the same 300 records as the inspection history.
func (c *Center) Post(id, kind string) {
	m, ok := notification(id, kind)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.recent, id) {
		return
	}
	c.recent = append(c.recent, id)
	if len(c.recent) > 300 {
		c.recent = c.recent[1:]
	}
	select {
	case c.queue <- m:
	default:
		c.status.Permission = "failed"
	}
}

func (c *Center) result(ok bool) {
	c.mu.Lock()
	previous := c.status.Permission
	if ok {
		c.status.Permission = ""
	} else {
		c.status.Permission = "failed"
	}
	changed := previous != c.status.Permission
	c.mu.Unlock()
	if changed {
		c.notifyChange()
	}
}

func (c *Center) activate(id string) {
	if !validID(id) {
		return
	}
	c.mu.Lock()
	c.status.EventID = id
	c.status.Sequence++
	clicked := c.clicked
	c.mu.Unlock()
	if clicked != nil {
		clicked()
	}
}

// Keep the last click until the webview has loaded. A sequence lets the UI
// distinguish a second click from polling the same status.
func (c *Center) Status() Status {
	p := c.platform.permission()
	c.mu.Lock()
	defer c.mu.Unlock()
	status := c.status
	if p != allowed || status.Permission == "" {
		status.Permission = p
	}
	return status
}

func (c *Center) RequestPermission() {
	if c.platform.permission() == prompt {
		c.platform.request()
	}
}

func (c *Center) Close() {
	c.Bind(nil, nil)
	close(c.stop)
	<-c.done
}
