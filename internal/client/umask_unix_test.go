//go:build unix

package client

import "syscall"

func setUmask(m int) int { return syscall.Umask(m) }
