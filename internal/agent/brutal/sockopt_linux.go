//go:build linux

package brutal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// Kernel sockopt constants defined by HyNetworks/tcp-brutal (brutal.h).
	TCPBrutalParams  = 23301
	TCPBrutalVersion = 23302

	MinBrutalRateBytesPerSec = 65536 // 64 KB/s floor (~0.5 Mbps)
	MinBrutalCwndGain        = 5     // 0.5x
	MaxBrutalCwndGain        = 80    // 8.0x
)

// SetTCPCongestion switches a connected TCP socket to the requested congestion control algorithm.
// Handles EPERM gracefully when a locked route rule already pinned the same algorithm.
func SetTCPCongestion(fd int, algo string) error {
	algo = strings.TrimSpace(algo)
	if algo == "" {
		return errors.New("empty congestion control algorithm")
	}
	err := unix.SetsockoptString(fd, unix.IPPROTO_TCP, unix.TCP_CONGESTION, algo)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EPERM) {
		if cur, gerr := GetTCPCongestion(fd); gerr == nil && cur == algo {
			return nil
		}
	}
	return err
}

// GetTCPCongestion reads the active TCP congestion control algorithm on fd.
func GetTCPCongestion(fd int) (string, error) {
	s, err := unix.GetsockoptString(fd, unix.IPPROTO_TCP, unix.TCP_CONGESTION)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(s, "\x00"), nil
}

// SetBrutalParams configures TCP Brutal rate (bytes/sec), cwnd_gain (tenths), and v2 group_id.
// Uses the 20-byte packed v2 struct (<QIQ) and automatically falls back to 12-byte v1 (<QI) if
// running against an older v1 tcp-brutal module.
func SetBrutalParams(fd int, rateBytesPerSec uint64, cwndGain uint32, groupID uint64) error {
	_, _, err := setBrutalParamsDetailed(fd, rateBytesPerSec, cwndGain, groupID)
	return err
}

// --- 单独记录 EPERM，避免把未确认的写入当作内核回执 ---
func setBrutalParamsDetailed(fd int, rateBytesPerSec uint64, cwndGain uint32, groupID uint64) (usedV2 bool, unverified bool, err error) {
	if rateBytesPerSec < MinBrutalRateBytesPerSec {
		rateBytesPerSec = MinBrutalRateBytesPerSec
	}
	if cwndGain < MinBrutalCwndGain {
		cwndGain = MinBrutalCwndGain
	}
	if cwndGain > MaxBrutalCwndGain {
		cwndGain = MaxBrutalCwndGain
	}

	var buf20 [20]byte
	binary.LittleEndian.PutUint64(buf20[0:8], rateBytesPerSec)
	binary.LittleEndian.PutUint32(buf20[8:12], cwndGain)
	binary.LittleEndian.PutUint64(buf20[12:20], groupID)

	_, _, errno := syscall.Syscall6(
		syscall.SYS_SETSOCKOPT,
		uintptr(fd),
		uintptr(unix.IPPROTO_TCP),
		uintptr(TCPBrutalParams),
		uintptr(unsafe.Pointer(&buf20[0])),
		uintptr(len(buf20)),
		0,
	)
	if errno == 0 {
		return true, false, nil
	}
	if errno == syscall.EPERM {
		return true, true, nil
	}
	if errno == syscall.EINVAL {
		// Fallback for legacy tcp-brutal v1 (12-byte struct without group_id).
		_, _, errno12 := syscall.Syscall6(
			syscall.SYS_SETSOCKOPT,
			uintptr(fd),
			uintptr(unix.IPPROTO_TCP),
			uintptr(TCPBrutalParams),
			uintptr(unsafe.Pointer(&buf20[0])),
			uintptr(12),
			0,
		)
		if errno12 == 0 {
			return false, false, nil
		}
		if errno12 == syscall.EPERM {
			return false, true, nil
		}
		return false, false, errno12
	}
	return false, false, errno
}

// GetBrutalVersion queries TCP_BRUTAL_VERSION (23302) on an established socket running brutal.
func GetBrutalVersion(fd int) (uint32, error) {
	var ver uint32
	vlen := uint32(unsafe.Sizeof(ver))
	_, _, errno := syscall.Syscall6(
		syscall.SYS_GETSOCKOPT,
		uintptr(fd),
		uintptr(unix.IPPROTO_TCP),
		uintptr(TCPBrutalVersion),
		uintptr(unsafe.Pointer(&ver)),
		uintptr(unsafe.Pointer(&vlen)),
		0,
	)
	if errno != 0 {
		return 0, errno
	}
	return ver, nil
}

// ProbeBrutalModuleVersion opens an ephemeral loopback TCP socket pair to verify live
// TCP_CONGESTION="brutal" activation and query exact v1 vs v2 version from the kernel module.
func ProbeBrutalModuleVersion() (versionStr string, loaded bool, isV2 bool) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", false, false
	}
	defer func() { _ = ln.Close() }()

	done := make(chan net.Conn, 1)
	go func() {
		c, aerr := ln.Accept()
		if aerr == nil {
			done <- c
		} else {
			done <- nil
		}
	}()

	cli, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		return "", false, false
	}
	defer func() { _ = cli.Close() }()

	srv := <-done
	if srv == nil {
		return "", false, false
	}
	defer func() { _ = srv.Close() }()

	tcpConn, ok := srv.(*net.TCPConn)
	if !ok {
		return "", false, false
	}
	rc, err := tcpConn.SyscallConn()
	if err != nil {
		return "", false, false
	}

	var ccErr error
	var ver uint32
	var verErr error
	_ = rc.Control(func(fd uintptr) {
		ccErr = SetTCPCongestion(int(fd), "brutal")
		if ccErr == nil {
			ver, verErr = GetBrutalVersion(int(fd))
		}
	})
	if ccErr != nil {
		return "", false, false
	}
	loaded = true
	if verErr != nil {
		// ENOPROTOOPT on TCP_BRUTAL_VERSION indicates tcp-brutal v1.x.
		return "1.x", true, false
	}
	major := (ver >> 16) & 0xff
	minor := (ver >> 8) & 0xff
	patch := ver & 0xff
	return fmt.Sprintf("%d.%d.%d", major, minor, patch), true, ver >= 0x020000
}

// ReadTCPInfo reads Linux kernel TCP_INFO counters from an active socket FD.
func ReadTCPInfo(fd int) (SocketMetrics, error) {
	ti, err := unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO)
	if err != nil || ti == nil {
		return SocketMetrics{}, err
	}
	mss := ti.Snd_mss
	if mss == 0 {
		mss = 1448
	}
	return SocketMetrics{
		RTTMs:           float64(ti.Rtt) / 1000.0,
		MinRTTMs:        float64(ti.Min_rtt) / 1000.0,
		DeliveryRateBps: ti.Delivery_rate,
		PacingRateBps:   ti.Pacing_rate,
		BytesAcked:      ti.Bytes_acked,
		BytesSent:       ti.Bytes_sent,
		TotalRetrans:    ti.Total_retrans,
		Lost:            ti.Lost,
		Retrans:         ti.Retrans,
		SndCwnd:         ti.Snd_cwnd,
		SndMSS:          mss,
		NotsentBytes:    ti.Notsent_bytes,
		Unacked:         ti.Unacked,
	}, nil
}
