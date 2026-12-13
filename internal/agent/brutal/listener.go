package brutal

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"syscall"
)

// --- 只有双栈通配监听缺少 IPv6 支持时才回退，端口占用和单栈错误直接交给上层回滚 ---
func listenTCP(network, host string, port int, listen func(string, string) (net.Listener, error)) (net.Listener, error) {
	v4 := netip.IPv4Unspecified().String()
	if network == "" {
		network = "tcp"
		if host == v4 {
			network = "tcp4"
		}
	}
	service := strconv.Itoa(port)
	addr := net.JoinHostPort(host, service)
	ln, err := listen(network, addr)
	if err != nil && network == "tcp" && (host == "::" || host == "") &&
		(errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT)) {
		addr = net.JoinHostPort(v4, service)
		ln, err = listen("tcp4", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("brutal proxy listen %s: %w", addr, err)
	}
	return ln, nil
}
