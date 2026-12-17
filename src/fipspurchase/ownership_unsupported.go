//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package fipspurchase

import (
	"errors"
	"os"
)

func tryIntentLock(*os.File) (bool, error) {
	return false, errors.New("fipspurchase: intent ownership unsupported on this platform")
}
