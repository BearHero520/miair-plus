//go:build windows

package miplay

import "syscall"

func setMDNSSocketOptions(network, address string, c syscall.RawConn) error {
	return c.Control(func(fd uintptr) {
		h := syscall.Handle(fd)
		_ = syscall.SetsockoptInt(h, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		_ = syscall.SetsockoptInt(h, syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_TTL, 255)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 0)
	})
}
