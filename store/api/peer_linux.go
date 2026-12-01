//go:build linux

package api

import (
	"errors"
	"fmt"
	"net"
	"syscall"
)

// PeerUID is the uid of the process on the other end of a Unix socket
// connection, as the kernel recorded it when that process connected
// (SO_PEERCRED): the caller can't choose what it says. A connection a
// listener wrapped (LimitListener's) is read through its NetConn.
func PeerUID(c net.Conn) (int, error) {
	for {
		w, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		c = w.NetConn()
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1, errors.New("not a Unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if credErr != nil {
		return -1, fmt.Errorf("SO_PEERCRED: %w", credErr)
	}
	return int(cred.Uid), nil
}
