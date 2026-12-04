//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package fipspurchase

import (
	"errors"
	"os"
	"syscall"
)

func tryIntentLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}
