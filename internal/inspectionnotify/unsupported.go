//go:build (!darwin && !windows) || (darwin && !cgo)

package inspectionnotify

type unsupported struct{}

func newPlatform(*Center) driver       { return unsupported{} }
func (unsupported) permission() string { return unavailable }
func (unsupported) request()           {}
func (unsupported) send(message) bool  { return false }
func (unsupported) close()             {}
