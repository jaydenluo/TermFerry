//go:build !darwin && !windows

package update

import (
	"context"
	"errors"
)

func AssetSuffix() string { return "" }

func installPackage(context.Context, string, func() error) error {
	return errors.New("automatic updates are unavailable on this platform")
}
