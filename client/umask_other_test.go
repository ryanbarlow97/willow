//go:build !unix

package client

func setUmask(m int) int { return 0 }
