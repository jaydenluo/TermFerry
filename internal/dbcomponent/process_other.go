//go:build !windows

package dbcomponent

import "os/exec"

func hideWindow(*exec.Cmd) {}
