//go:build !darwin && !windows

package update

import (
	"context"
	"errors"
)

func AssetSuffix() string { return "" }

func (*Prepared) stage(context.Context, string) error {
	return errors.New("automatic updates are unavailable on this platform")
}
