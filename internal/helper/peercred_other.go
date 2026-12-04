//go:build !linux && !darwin

package helper

import (
	"errors"
	"net"
)

// peerUID is unsupported here, so every peer is rejected.
func peerUID(net.Conn) (uint32, error) {
	return 0, errors.New("peer credentials unsupported on this platform")
}
