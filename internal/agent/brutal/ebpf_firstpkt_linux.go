//go:build linux

package brutal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	bpfCmdMapCreate      = 0
	bpfCmdMapLookupElem  = 1
	bpfCmdMapUpdateElem  = 2
	bpfCmdMapDeleteElem  = 3
	bpfCmdProgLoad       = 5
	bpfCmdObjGetInfoByFD = 15

	bpfMapTypeHash    = 1
	bpfMapTypeArray   = 2
	bpfMapTypeLRUHash = 9

	bpfProgTypeSchedCls = 3
)

type bpfMapCreateAttr struct {
	MapType    uint32
	KeySize    uint32
	ValueSize  uint32
	MaxEntries uint32
	MapFlags   uint32
}

type bpfMapElemAttr struct {
	MapFD uint32
	Pad   uint32
	Key   uint64
	Value uint64
	Flags uint64
}

type bpfProgLoadAttr struct {
	ProgType    uint32
	InsnCnt     uint32
	Insns       uint64
	License     uint64
	LogLevel    uint32
	LogSize     uint32
	LogBuf      uint64
	KernVersion uint32
	ProgFlags   uint32
	ProgName    [16]byte
}

type bpfObjGetInfoAttr struct {
	BpfFD   uint32
	InfoLen uint32
	Info    uint64
}

type bpfProgInfoHeader struct {
	Type uint32
	ID   uint32
	Tag  [8]byte
}

func newFirstPacketAccelerator(dataDir string) *firstPacketAccelerator {
	return newFirstPacketAcceleratorWithBackend(dataDir, newLinuxFirstPktBackend())
}

type linuxFirstPktBackend struct {
	progFD      int
	portsMapFD  int
	flowsMapFD  int
	configMapFD int
	budgetMapFD int
	statsMapFD  int
}

func newLinuxFirstPktBackend() *linuxFirstPktBackend {
	return &linuxFirstPktBackend{
		progFD:      -1,
		portsMapFD:  -1,
		flowsMapFD:  -1,
		configMapFD: -1,
		budgetMapFD: -1,
		statsMapFD:  -1,
	}
}

func (b *linuxFirstPktBackend) IsRoot() bool { return os.Geteuid() == 0 }
func (b *linuxFirstPktBackend) PID() int     { return os.Getpid() }

func (b *linuxFirstPktBackend) ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

func (b *linuxFirstPktBackend) DiscoverDefaultLinks() ([]firstPktLinkDesc, error) {
	ifaces, err := discoverDefaultEgressLinks()
	if err != nil {
		return nil, err
	}
	out := make([]firstPktLinkDesc, 0, len(ifaces))
	for _, lnk := range ifaces {
		attrs := lnk.Attrs()
		if attrs == nil {
			continue
		}
		out = append(out, firstPktLinkDesc{
			Index: attrs.Index,
			Name:  attrs.Name,
			HasFQ: linkHasFQQdisc(lnk),
		})
	}
	return out, nil
}

func (b *linuxFirstPktBackend) ListFilters(linkIndex int) ([]firstPktFilterDesc, error) {
	flts, err := netlink.FilterList(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: linkIndex}}, netlink.HANDLE_MIN_EGRESS)
	if err != nil {
		return nil, err
	}
	out := make([]firstPktFilterDesc, 0, len(flts))
	for _, flt := range flts {
		attrs := flt.Attrs()
		if attrs == nil {
			continue
		}
		desc := firstPktFilterDesc{
			LinkIndex: linkIndex,
			Priority:  attrs.Priority,
			Handle:    attrs.Handle,
			Type:      flt.Type(),
		}
		if bf, ok := flt.(*netlink.BpfFilter); ok {
			desc.Name = bf.Name
			if bf.Id > 0 {
				desc.ProgID = uint32(bf.Id)
			}
		}
		out = append(out, desc)
	}
	return out, nil
}

func (b *linuxFirstPktBackend) EnsureClsact(linkIndex int) error {
	lnk := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: linkIndex}}
	return ensureClsactQdisc(lnk)
}

func (b *linuxFirstPktBackend) LoadProgram(name string) (int, uint32, error) {
	portsFD, err := bpfMapCreate(bpfMapTypeHash, 4, 4, firstPktPortsMapMaxEntries)
	if err != nil {
		return -1, 0, fmt.Errorf("创建 ports BPF map 失败: %w", err)
	}
	flowsFD, err := bpfMapCreate(bpfMapTypeLRUHash, firstPktFlowKeySize, firstPktFlowValSize, firstPktFlowMapMaxEntries)
	if err != nil {
		closeAllFDs(portsFD)
		return -1, 0, fmt.Errorf("创建 flows LRU BPF map 失败: %w", err)
	}
	configFD, err := bpfMapCreate(bpfMapTypeArray, 4, firstPktConfigValSize, 1)
	if err != nil {
		closeAllFDs(portsFD, flowsFD)
		return -1, 0, fmt.Errorf("创建 config BPF map 失败: %w", err)
	}
	budgetFD, err := bpfMapCreate(bpfMapTypeLRUHash, 4, firstPktBudgetValSize, firstPktBudgetMapEntries)
	if err != nil {
		closeAllFDs(portsFD, flowsFD, configFD)
		return -1, 0, fmt.Errorf("创建 budget BPF map 失败: %w", err)
	}
	statsFD, err := bpfMapCreate(bpfMapTypeArray, 4, firstPktStatsValSize, 1)
	if err != nil {
		closeAllFDs(portsFD, flowsFD, configFD, budgetFD)
		return -1, 0, fmt.Errorf("创建 stats BPF map 失败: %w", err)
	}

	fds := firstPacketMapFDs{
		Ports:  int32(portsFD),
		Flows:  int32(flowsFD),
		Config: int32(configFD),
		Budget: int32(budgetFD),
		Stats:  int32(statsFD),
	}
	insns, err := buildFirstPacketProgram(fds)
	if err != nil {
		closeAllFDs(portsFD, flowsFD, configFD, budgetFD, statsFD)
		return -1, 0, fmt.Errorf("构建首包双发 eBPF 字节码失败: %w", err)
	}

	progFD, err := bpfProgLoadSchedCls(insns, name)
	if err != nil {
		closeAllFDs(portsFD, flowsFD, configFD, budgetFD, statsFD)
		return -1, 0, fmt.Errorf("内核加载首包双发 eBPF 失败: %w", err)
	}

	progID, err := bpfProgGetIDByFD(progFD)
	if err != nil {
		closeAllFDs(progFD, portsFD, flowsFD, configFD, budgetFD, statsFD)
		return -1, 0, fmt.Errorf("查询首包双发 eBPF Program ID 失败: %w", err)
	}

	b.portsMapFD = portsFD
	b.flowsMapFD = flowsFD
	b.configMapFD = configFD
	b.budgetMapFD = budgetFD
	b.statsMapFD = statsFD
	b.progFD = progFD
	return progFD, progID, nil
}

func (b *linuxFirstPktBackend) FilterAdd(linkIndex int, progFD int, _ uint32) error {
	flt := &netlink.BpfFilter{
		FilterAttrs: netlink.FilterAttrs{
			LinkIndex: linkIndex,
			Parent:    netlink.HANDLE_MIN_EGRESS,
			Handle:    firstPktTCHandle,
			Protocol:  unix.ETH_P_ALL,
			Priority:  firstPktTCPrio,
		},
		Fd:           progFD,
		Name:         firstPktFilterName,
		DirectAction: true,
	}
	return netlink.FilterAdd(flt)
}

func (b *linuxFirstPktBackend) FilterDel(linkIndex int, desc firstPktFilterDesc) error {
	flt := &netlink.BpfFilter{
		FilterAttrs: netlink.FilterAttrs{
			LinkIndex: linkIndex,
			Parent:    netlink.HANDLE_MIN_EGRESS,
			Handle:    desc.Handle,
			Protocol:  unix.ETH_P_ALL,
			Priority:  desc.Priority,
		},
		Name:         desc.Name,
		Id:           int(desc.ProgID),
		DirectAction: true,
	}
	if err := netlink.FilterDel(flt); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

func (b *linuxFirstPktBackend) WriteConfig(cfg firstPacketRuntimeConfig) error {
	if b.configMapFD < 0 {
		return nil
	}
	var key uint32
	encoded := encodeFirstPacketConfig(cfg)
	return bpfMapUpdateElem(b.configMapFD, unsafe.Pointer(&key), unsafe.Pointer(&encoded[0]), 0)
}

func (b *linuxFirstPktBackend) PutPort(port uint32) error {
	if b.portsMapFD < 0 {
		return nil
	}
	k := port
	one := uint32(1)
	return bpfMapUpdateElem(b.portsMapFD, unsafe.Pointer(&k), unsafe.Pointer(&one), 0)
}

func (b *linuxFirstPktBackend) DeletePort(port uint32) error {
	if b.portsMapFD < 0 {
		return nil
	}
	k := port
	err := bpfMapDeleteElem(b.portsMapFD, unsafe.Pointer(&k))
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

func (b *linuxFirstPktBackend) ReadStats() (firstPacketCounters, error) {
	if b.statsMapFD < 0 {
		return firstPacketCounters{}, nil
	}
	var key uint32
	var raw [firstPktStatsValSize]byte
	if err := bpfMapLookupElem(b.statsMapFD, unsafe.Pointer(&key), unsafe.Pointer(&raw[0])); err != nil {
		return firstPacketCounters{}, err
	}
	return decodeFirstPacketCounters(raw), nil
}

func (b *linuxFirstPktBackend) CloseRuntime() {
	closeAllFDs(b.progFD, b.portsMapFD, b.flowsMapFD, b.configMapFD, b.budgetMapFD, b.statsMapFD)
	b.progFD = -1
	b.portsMapFD = -1
	b.flowsMapFD = -1
	b.configMapFD = -1
	b.budgetMapFD = -1
	b.statsMapFD = -1
}

func closeAllFDs(fds ...int) {
	for _, fd := range fds {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}
}

func ensureClsactQdisc(lnk netlink.Link) error {
	qdiscs, err := netlink.QdiscList(lnk)
	if err == nil {
		for _, q := range qdiscs {
			if q.Type() == "clsact" {
				return nil
			}
		}
	}
	qdisc := &netlink.GenericQdisc{
		QdiscAttrs: netlink.QdiscAttrs{
			LinkIndex: lnk.Attrs().Index,
			Handle:    netlink.MakeHandle(0xffff, 0),
			Parent:    netlink.HANDLE_CLSACT,
		},
		QdiscType: "clsact",
	}
	if err := netlink.QdiscAdd(qdisc); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	return nil
}

func linkHasFQQdisc(lnk netlink.Link) bool {
	qdiscs, err := netlink.QdiscList(lnk)
	if err != nil {
		return false
	}
	for _, q := range qdiscs {
		t := strings.ToLower(strings.TrimSpace(q.Type()))
		if t == "fq" {
			return true
		}
	}
	return false
}

func discoverDefaultEgressLinks() ([]netlink.Link, error) {
	routes, err := netlink.RouteList(nil, netlink.FAMILY_ALL)
	if err != nil {
		return nil, err
	}
	seen := make(map[int]struct{})
	var links []netlink.Link
	for _, r := range routes {
		if r.LinkIndex <= 0 {
			continue
		}
		if r.Dst != nil {
			ones, _ := r.Dst.Mask.Size()
			if ones != 0 {
				continue
			}
		}
		if _, dup := seen[r.LinkIndex]; dup {
			continue
		}
		lnk, lerr := netlink.LinkByIndex(r.LinkIndex)
		if lerr != nil || lnk.Attrs() == nil {
			continue
		}
		attrs := lnk.Attrs()
		if attrs.Flags&net.FlagLoopback != 0 || attrs.Flags&net.FlagUp == 0 {
			continue
		}
		if lnk.Type() == "wireguard" || lnk.Type() == "tun" || lnk.Type() == "ipip" || lnk.Type() == "sit" {
			continue
		}
		seen[r.LinkIndex] = struct{}{}
		links = append(links, lnk)
	}
	slices.SortFunc(links, func(a, b netlink.Link) int {
		return strings.Compare(a.Attrs().Name, b.Attrs().Name)
	})
	return links, nil
}

func bpfMapCreate(mapType, keySize, valSize, maxEntries uint32) (int, error) {
	attr := bpfMapCreateAttr{
		MapType:    mapType,
		KeySize:    keySize,
		ValueSize:  valSize,
		MaxEntries: maxEntries,
	}
	fd, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdMapCreate, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

func bpfMapLookupElem(fd int, key, val unsafe.Pointer) error {
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(key)),
		Value: uint64(uintptr(val)),
	}
	_, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdMapLookupElem, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(key)
	runtime.KeepAlive(val)
	if errno != 0 {
		return errno
	}
	return nil
}

func bpfMapUpdateElem(fd int, key, val unsafe.Pointer, flags uint64) error {
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(key)),
		Value: uint64(uintptr(val)),
		Flags: flags,
	}
	_, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdMapUpdateElem, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(key)
	runtime.KeepAlive(val)
	if errno != 0 {
		return errno
	}
	return nil
}

func bpfMapDeleteElem(fd int, key unsafe.Pointer) error {
	attr := bpfMapElemAttr{
		MapFD: uint32(fd),
		Key:   uint64(uintptr(key)),
	}
	_, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdMapDeleteElem, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(key)
	if errno != 0 {
		return errno
	}
	return nil
}

func bpfProgGetIDByFD(fd int) (uint32, error) {
	var info bpfProgInfoHeader
	attr := bpfObjGetInfoAttr{
		BpfFD:   uint32(fd),
		InfoLen: uint32(unsafe.Sizeof(info)),
		Info:    uint64(uintptr(unsafe.Pointer(&info))),
	}
	_, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdObjGetInfoByFD, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(&info)
	if errno != 0 {
		return 0, errno
	}
	return info.ID, nil
}

func encodeBPFInsns(insns []bpfInsn) []byte {
	buf := make([]byte, len(insns)*8)
	for i, ins := range insns {
		off := i * 8
		buf[off] = ins.Code
		buf[off+1] = ins.Regs
		binary.LittleEndian.PutUint16(buf[off+2:off+4], uint16(ins.Off))
		binary.LittleEndian.PutUint32(buf[off+4:off+8], uint32(ins.Imm))
	}
	return buf
}

func bpfProgLoadSchedCls(insns []bpfInsn, name string) (int, error) {
	raw := encodeBPFInsns(insns)
	license := []byte("GPL\x00")
	attr := bpfProgLoadAttr{
		ProgType: bpfProgTypeSchedCls,
		InsnCnt:  uint32(len(insns)),
		Insns:    uint64(uintptr(unsafe.Pointer(&raw[0]))),
		License:  uint64(uintptr(unsafe.Pointer(&license[0]))),
	}
	copy(attr.ProgName[:], name)

	fd, _, errno := unix.Syscall(unix.SYS_BPF, bpfCmdProgLoad, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(raw)
	runtime.KeepAlive(license)
	if errno == 0 {
		return int(fd), nil
	}

	logBuf := make([]byte, 16*1024)
	attr.LogLevel = 1
	attr.LogSize = uint32(len(logBuf))
	attr.LogBuf = uint64(uintptr(unsafe.Pointer(&logBuf[0])))
	fd2, _, errno2 := unix.Syscall(unix.SYS_BPF, bpfCmdProgLoad, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr))
	runtime.KeepAlive(raw)
	runtime.KeepAlive(license)
	runtime.KeepAlive(logBuf)
	if errno2 == 0 {
		return int(fd2), nil
	}
	msg := strings.TrimSpace(string(bytes.TrimRight(logBuf, "\x00")))
	if len(msg) > 360 {
		msg = msg[len(msg)-360:]
	}
	if msg != "" {
		return -1, fmt.Errorf("%w (%s)", errno2, msg)
	}
	return -1, errno2
}
