//go:build !linux

package api

import (
	"errors"
	"net"
)

// PeerUID needs Linux's SO_PEERCRED; elsewhere no caller is known, so the
// engine answers none (it runs on Linux only).
func PeerUID(net.Conn) (int, error) {
	return -1, errors.New("the engine reads its callers with SO_PEERCRED, which needs Linux")
}
