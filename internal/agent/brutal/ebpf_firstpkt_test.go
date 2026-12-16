package brutal

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildFirstPacketProgramVerifierInvariants validates Linux eBPF verifier invariants offline:
// valid instruction boundaries, forward-only DAG (no loops), aligned stack accesses within [-512, 0),
// all 5 map FDs bound via BPF_PSEUDO_MAP_FD, and TC_ACT_UNSPEC (-1) exit semantics (K01).
func TestBuildFirstPacketProgramVerifierInvariants(t *testing.T) {
	fds := firstPacketMapFDs{Ports: 11, Flows: 22, Config: 33, Budget: 44, Stats: 55}
	insns, err := buildFirstPacketProgram(fds)
	if err != nil {
		t.Fatalf("buildFirstPacketProgram failed: %v", err)
	}
	if len(insns) < 120 || len(insns) > 512 {
		t.Fatalf("unexpected instruction count: %d", len(insns))
	}

	validStart := make(map[int]bool, len(insns))
	seenMapFDs := make(map[int32]int)
	for i := 0; i < len(insns); i++ {
		validStart[i] = true
		ins := insns[i]
		if ins.Code == (bpfLD | bpfDW | bpfIMM) {
			if i+1 >= len(insns) {
				t.Fatalf("truncated LD_IMM64 at %d", i)
			}
			if (ins.Regs >> 4) == bpfPseudoMapFD {
				seenMapFDs[ins.Imm]++
			}
			i++
		}
	}

	for name, fd := range map[string]int32{
		"ports": fds.Ports, "flows": fds.Flows, "config": fds.Config, "budget": fds.Budget, "stats": fds.Stats,
	} {
		if seenMapFDs[fd] == 0 {
			t.Fatalf("map %s (fd=%d) not referenced via BPF_PSEUDO_MAP_FD", name, fd)
		}
	}

	hasExit := false
	hasCloneCall := false
	for i := 0; i < len(insns); i++ {
		ins := insns[i]
		if ins.Code == (bpfLD | bpfDW | bpfIMM) {
			i++
			continue
		}
		cls := ins.Code & 0x07
		op := ins.Code & 0xf0

		if cls == bpfJMP {
			switch op {
			case bpfEXIT:
				hasExit = true
			case bpfCALL:
				if ins.Imm == bpfFuncCloneRedirect {
					hasCloneCall = true
				}
			default:
				target := i + 1 + int(ins.Off)
				if ins.Off <= 0 {
					t.Fatalf("non-forward jump at %d (off=%d) risks verifier loop rejection", i, ins.Off)
				}
				if !validStart[target] {
					t.Fatalf("jump at %d targets invalid/mid-LD_IMM64 index %d", i, target)
				}
			}
		}

		dst := ins.Regs & 0x0f
		src := ins.Regs >> 4
		if (cls == bpfSTX && dst == regFP) || (cls == bpfLDX && src == regFP) {
			sizeCode := ins.Code & 0x18
			align := int16(1)
			switch sizeCode {
			case bpfH:
				align = 2
			case bpfW:
				align = 4
			case bpfDW:
				align = 8
			}
			if ins.Off >= 0 || ins.Off < -512 {
				t.Fatalf("out-of-range stack offset %d at insn %d", ins.Off, i)
			}
			if (-ins.Off)%align != 0 {
				t.Fatalf("unaligned stack offset %d (need %dB align) at insn %d", ins.Off, align, i)
			}
		}
	}

	if !hasExit || !hasCloneCall {
		t.Fatalf("missing required instructions: hasExit=%v hasCloneCall=%v", hasExit, hasCloneCall)
	}
	if last := insns[len(insns)-1]; last.Code != (bpfJMP | bpfEXIT) {
		t.Fatalf("program must end with BPF_EXIT, got 0x%02x", last.Code)
	}
	if prev := insns[len(insns)-2]; prev.Code != (bpfALU64|bpfMOV|bpfK) || prev.Imm != tcActUnspec {
		t.Fatalf("exit must return TC_ACT_UNSPEC (-1), got code=0x%02x imm=%d", prev.Code, prev.Imm)
	}
}

// --- Lightweight eBPF instruction interpreter for exact K01/K03/K04/K09 behavioral verification ---

type simCloneEvent struct {
	Ifindex uint32
	Mark    uint32
	Tstamp  uint64
	SkbLen  uint32
}

type simBPFVM struct {
	insns       []bpfInsn
	fds         firstPacketMapFDs
	ports       map[uint32][]byte
	flows       map[string][]byte
	cfg         [firstPktConfigValSize]byte
	budget      map[uint32][]byte // F07: per-second epoch LRU hash (u32 epoch -> u64 used_bytes)
	stats       [firstPktStatsValSize]byte
	nowNs       uint64
	cloneReturn int64
	clones      []simCloneEvent
}

func newSimBPFVM(t *testing.T, cfg firstPacketRuntimeConfig, ports ...uint16) *simBPFVM {
	t.Helper()
	fds := firstPacketMapFDs{Ports: 11, Flows: 22, Config: 33, Budget: 44, Stats: 55}
	insns, err := buildFirstPacketProgram(fds)
	if err != nil {
		t.Fatal(err)
	}
	pm := make(map[uint32][]byte, len(ports))
	for _, p := range ports {
		var v [4]byte
		binary.LittleEndian.PutUint32(v[:], 1)
		pm[uint32(p)] = v[:]
	}
	return &simBPFVM{
		insns:  insns,
		fds:    fds,
		ports:  pm,
		flows:  make(map[string][]byte),
		cfg:    encodeFirstPacketConfig(cfg),
		budget: make(map[uint32][]byte),
		nowNs:  10_000_000_000, // 10s
	}
}

func (vm *simBPFVM) budgetUsed(epoch uint32) uint64 {
	b, ok := vm.budget[epoch]
	if !ok || len(b) < 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b[:8])
}

type simSKB struct {
	Len      uint32
	Mark     uint32
	Protocol uint32
	Ifindex  uint32
	Tstamp   uint64
	Data     []byte
}

func (vm *simBPFVM) run(t *testing.T, skb *simSKB) int64 {
	return vm.runWithHook(t, skb, nil)
}

// runWithHook allows F07 cross-second concurrency tests to pause/interleave another packet at
// any exact production BPF instruction boundary (e.g. between BPF_NOEXIST lookup miss and insert,
// or during bpf_clone_redirect) without altering production bytecode.
func (vm *simBPFVM) runWithHook(t *testing.T, skb *simSKB, onHook func(event string, pc int)) int64 {
	t.Helper()
	// Synthetic address space:
	// [0x1000..0x1100): ctx struct __sk_buff
	// [0x2000..0x2000+len(Data)): packet bytes
	// [0x3000..0x3200): stack (fp = 0x3200)
	// [0x4000+): dynamically mapped map values during this run
	const (
		baseCtx   = uint64(0x1000)
		baseData  = uint64(0x2000)
		baseStack = uint64(0x3000)
		fpInit    = baseStack + 512
		baseMaps  = uint64(0x4000)
	)
	var stack [512]byte
	var mapPtrs []struct {
		addr uint64
		buf  []byte
	}
	allocMapPtr := func(buf []byte) uint64 {
		addr := baseMaps + uint64(len(mapPtrs))*0x1000
		mapPtrs = append(mapPtrs, struct {
			addr uint64
			buf  []byte
		}{addr: addr, buf: buf})
		return addr
	}

	readSlice := func(addr uint64, sz int) []byte {
		if addr >= baseStack && addr+uint64(sz) <= fpInit {
			off := addr - baseStack
			return stack[off : off+uint64(sz)]
		}
		if addr >= baseData && addr+uint64(sz) <= baseData+uint64(len(skb.Data)) {
			off := addr - baseData
			return skb.Data[off : off+uint64(sz)]
		}
		for _, mp := range mapPtrs {
			if addr >= mp.addr && addr+uint64(sz) <= mp.addr+uint64(len(mp.buf)) {
				off := addr - mp.addr
				return mp.buf[off : off+uint64(sz)]
			}
		}
		t.Fatalf("invalid BPF memory read at 0x%x size %d", addr, sz)
		return nil
	}

	loadMem := func(addr uint64, sz int) uint64 {
		if addr >= baseCtx && addr < baseCtx+0x200 {
			off := int(addr - baseCtx)
			switch off {
			case skbOffLen:
				return uint64(skb.Len)
			case skbOffMark:
				return uint64(skb.Mark)
			case skbOffProtocol:
				return uint64(skb.Protocol)
			case skbOffIfindex:
				return uint64(skb.Ifindex)
			case skbOffData:
				return baseData
			case skbOffDataEnd:
				return baseData + uint64(len(skb.Data))
			case skbOffTstamp:
				return skb.Tstamp
			default:
				t.Fatalf("unsupported ctx load off=%d", off)
			}
		}
		b := readSlice(addr, sz)
		switch sz {
		case 1:
			return uint64(b[0])
		case 2:
			return uint64(binary.LittleEndian.Uint16(b))
		case 4:
			return uint64(binary.LittleEndian.Uint32(b))
		case 8:
			return binary.LittleEndian.Uint64(b)
		}
		t.Fatalf("invalid load size %d", sz)
		return 0
	}

	storeMem := func(addr uint64, sz int, val uint64) {
		if addr >= baseCtx && addr < baseCtx+0x200 {
			off := int(addr - baseCtx)
			switch off {
			case skbOffMark:
				skb.Mark = uint32(val)
				return
			case skbOffTstamp:
				skb.Tstamp = val
				return
			default:
				t.Fatalf("unsupported ctx store off=%d", off)
			}
		}
		b := readSlice(addr, sz)
		switch sz {
		case 1:
			b[0] = byte(val)
		case 2:
			binary.LittleEndian.PutUint16(b, uint16(val))
		case 4:
			binary.LittleEndian.PutUint32(b, uint32(val))
		case 8:
			binary.LittleEndian.PutUint64(b, val)
		default:
			t.Fatalf("invalid store size %d", sz)
		}
	}

	var regs [11]uint64
	regs[regR1] = baseCtx
	regs[regFP] = fpInit

	for pc := 0; pc < len(vm.insns); {
		ins := vm.insns[pc]
		dst := ins.Regs & 0x0f
		src := ins.Regs >> 4
		cls := ins.Code & 0x07
		op := ins.Code & 0xf0

		switch cls {
		case bpfLD:
			if ins.Code == (bpfLD | bpfDW | bpfIMM) {
				regs[dst] = uint64(uint32(ins.Imm))
				pc += 2
				continue
			}
			t.Fatalf("unsupported bpfLD 0x%02x at %d", ins.Code, pc)
		case bpfLDX:
			sz := map[uint8]int{bpfB: 1, bpfH: 2, bpfW: 4, bpfDW: 8}[ins.Code&0x18]
			regs[dst] = loadMem(uint64(int64(regs[src])+int64(ins.Off)), sz)
		case bpfSTX:
			sz := map[uint8]int{bpfB: 1, bpfH: 2, bpfW: 4, bpfDW: 8}[ins.Code&0x18]
			addr := uint64(int64(regs[dst]) + int64(ins.Off))
			if (ins.Code & 0xe0) == bpfXADD {
				cur := loadMem(addr, sz)
				storeMem(addr, sz, cur+regs[src])
			} else {
				storeMem(addr, sz, regs[src])
			}
		case bpfALU:
			var rhs uint32
			if (ins.Code & 0x08) == bpfX {
				rhs = uint32(regs[src])
			} else {
				rhs = uint32(ins.Imm)
			}
			lhs := uint32(regs[dst])
			switch op {
			case bpfMOV:
				regs[dst] = uint64(rhs)
			case bpfADD:
				regs[dst] = uint64(lhs + rhs)
			case bpfSUB:
				regs[dst] = uint64(lhs - rhs)
			case bpfOR:
				regs[dst] = uint64(lhs | rhs)
			case bpfAND:
				regs[dst] = uint64(lhs & rhs)
			case bpfEND:
				switch ins.Imm {
				case 16:
					v := uint16(regs[dst])
					regs[dst] = uint64((v << 8) | (v >> 8))
				case 32:
					v := uint32(regs[dst])
					regs[dst] = uint64(((v & 0xff) << 24) | ((v & 0xff00) << 8) | ((v & 0xff0000) >> 8) | ((v >> 24) & 0xff))
				default:
					t.Fatalf("unsupported bswap size %d", ins.Imm)
				}
			default:
				t.Fatalf("unsupported ALU32 op 0x%02x at %d", op, pc)
			}
		case bpfALU64:
			var rhs uint64
			if (ins.Code & 0x08) == bpfX {
				rhs = regs[src]
			} else {
				rhs = uint64(int64(ins.Imm))
			}
			switch op {
			case bpfMOV:
				regs[dst] = rhs
			case bpfADD:
				regs[dst] += rhs
			case bpfSUB:
				regs[dst] -= rhs
			case bpfMUL:
				regs[dst] *= rhs
			case bpfDIV:
				if rhs == 0 {
					t.Fatalf("BPF division by zero at %d", pc)
				}
				regs[dst] /= rhs
			case bpfOR:
				regs[dst] |= rhs
			case bpfAND:
				regs[dst] &= rhs
			case bpfLSH:
				regs[dst] <<= rhs
			case bpfRSH:
				regs[dst] >>= rhs
			default:
				t.Fatalf("unsupported ALU64 op 0x%02x at %d", op, pc)
			}
		case bpfJMP:
			if op == bpfEXIT {
				return int64(regs[regR0])
			}
			if op == bpfJA {
				pc += 1 + int(ins.Off)
				continue
			}
			if op == bpfCALL {
				switch ins.Imm {
				case bpfFuncKtimeGetNs:
					regs[regR0] = vm.nowNs
				case bpfFuncMapLookupElem:
					fd := int32(regs[regR1])
					switch fd {
					case vm.fds.Ports:
						k := binary.LittleEndian.Uint32(readSlice(regs[regR2], 4))
						if v, ok := vm.ports[k]; ok {
							regs[regR0] = allocMapPtr(v)
						} else {
							regs[regR0] = 0
						}
					case vm.fds.Flows:
						k := string(readSlice(regs[regR2], firstPktFlowKeySize))
						if v, ok := vm.flows[k]; ok {
							regs[regR0] = allocMapPtr(v)
						} else {
							regs[regR0] = 0
						}
					case vm.fds.Config:
						regs[regR0] = allocMapPtr(vm.cfg[:])
					case vm.fds.Budget:
						k := binary.LittleEndian.Uint32(readSlice(regs[regR2], 4))
						if v, ok := vm.budget[k]; ok {
							regs[regR0] = allocMapPtr(v)
						} else {
							regs[regR0] = 0
							if onHook != nil {
								onHook("budget_lookup_miss", pc)
							}
						}
					case vm.fds.Stats:
						regs[regR0] = allocMapPtr(vm.stats[:])
					default:
						t.Fatalf("unknown map fd %d", fd)
					}
				case bpfFuncMapUpdateElem:
					fd := int32(regs[regR1])
					switch fd {
					case vm.fds.Flows:
						k := string(readSlice(regs[regR2], firstPktFlowKeySize))
						v := append([]byte(nil), readSlice(regs[regR3], firstPktFlowValSize)...)
						vm.flows[k] = v
						regs[regR0] = 0
					case vm.fds.Budget:
						k := binary.LittleEndian.Uint32(readSlice(regs[regR2], 4))
						flags := regs[regR4]
						if flags == bpfNoExist {
							if _, exists := vm.budget[k]; exists {
								regs[regR0] = ^uint64(16) // -EEXIST (-17)
								break
							}
						}
						v := append([]byte(nil), readSlice(regs[regR3], firstPktBudgetValSize)...)
						vm.budget[k] = v
						regs[regR0] = 0
					default:
						t.Fatalf("unexpected update fd %d", fd)
					}
				case bpfFuncMapDeleteElem:
					fd := int32(regs[regR1])
					if fd != vm.fds.Flows {
						t.Fatalf("unexpected delete fd %d", fd)
					}
					k := string(readSlice(regs[regR2], firstPktFlowKeySize))
					delete(vm.flows, k)
					regs[regR0] = 0
				case bpfFuncCloneRedirect:
					if onHook != nil {
						onHook("before_clone_return", pc)
					}
					if vm.cloneReturn == 0 {
						vm.clones = append(vm.clones, simCloneEvent{
							Ifindex: uint32(regs[regR2]),
							Mark:    skb.Mark,
							Tstamp:  skb.Tstamp,
							SkbLen:  skb.Len,
						})
					}
					regs[regR0] = uint64(vm.cloneReturn)
				default:
					t.Fatalf("unsupported helper %d", ins.Imm)
				}
				pc++
				continue
			}

			var rhs uint64
			if (ins.Code & 0x08) == bpfX {
				rhs = regs[src]
			} else {
				rhs = uint64(int64(ins.Imm))
			}
			lhs := regs[dst]
			taken := false
			switch op {
			case bpfJEQ:
				taken = lhs == rhs
			case bpfJNE:
				taken = lhs != rhs
			case bpfJGT:
				taken = lhs > rhs
			case bpfJGE:
				taken = lhs >= rhs
			case bpfJLT:
				taken = lhs < rhs
			case bpfJLE:
				taken = lhs <= rhs
			case bpfJSLT:
				taken = int64(lhs) < int64(rhs)
			case bpfJSLE:
				taken = int64(lhs) <= int64(rhs)
			default:
				t.Fatalf("unsupported JMP op 0x%02x at %d", op, pc)
			}
			if taken {
				pc += 1 + int(ins.Off)
				continue
			}
		default:
			t.Fatalf("unsupported class 0x%02x at %d", cls, pc)
		}
		pc++
	}
	t.Fatal("program fell off end without BPF_EXIT")
	return 0
}

func makeIPv4TCPPacket(srcIP, dstIP string, sport, dport uint16, seq uint32, flags uint8, payloadLen int, fragOff uint16) *simSKB {
	pkt := make([]byte, 54)
	binary.BigEndian.PutUint16(pkt[12:14], 0x0800)
	pkt[14] = 0x45
	binary.BigEndian.PutUint16(pkt[16:18], uint16(40+payloadLen))
	binary.BigEndian.PutUint16(pkt[20:22], fragOff)
	pkt[23] = 6 // TCP
	copy(pkt[26:30], netip.MustParseAddr(srcIP).AsSlice())
	copy(pkt[30:34], netip.MustParseAddr(dstIP).AsSlice())
	binary.BigEndian.PutUint16(pkt[34:36], sport)
	binary.BigEndian.PutUint16(pkt[36:38], dport)
	binary.BigEndian.PutUint32(pkt[38:42], seq)
	pkt[46] = 0x50 // doff = 5 (20B)
	pkt[47] = flags
	return &simSKB{
		Len:      uint32(54 + payloadLen),
		Protocol: ethPIPv4BE,
		Ifindex:  2,
		Data:     pkt,
	}
}

func makeIPv6TCPPacket(srcIP, dstIP string, sport, dport uint16, seq uint32, flags uint8, payloadLen int) *simSKB {
	pkt := make([]byte, 74)
	binary.BigEndian.PutUint16(pkt[12:14], 0x86DD)
	pkt[14] = 0x60
	binary.BigEndian.PutUint16(pkt[18:20], uint16(20+payloadLen))
	pkt[20] = 6 // TCP
	copy(pkt[22:38], netip.MustParseAddr(srcIP).AsSlice())
	copy(pkt[38:54], netip.MustParseAddr(dstIP).AsSlice())
	binary.BigEndian.PutUint16(pkt[54:56], sport)
	binary.BigEndian.PutUint16(pkt[56:58], dport)
	binary.BigEndian.PutUint32(pkt[58:62], seq)
	pkt[66] = 0x50
	pkt[67] = flags
	return &simSKB{
		Len:      uint32(74 + payloadLen),
		Protocol: ethPIPv6BE,
		Ifindex:  2,
		Data:     pkt,
	}
}

func TestFirstPacketProgramBehavior_K01_K03_K04_K09(t *testing.T) {
	baseCfg := firstPacketRuntimeConfig{
		MaxWindowBytes:    16384,
		MaxDupPkts:        16,
		DelayNs:           10_000_000,
		DataEnabled:       1,
		BudgetBytesPerSec: 1_000_000,
		MaxSynAckDups:     3,
		FlowTTLMs:         3000,
	}

	t.Run("strict-window-never-overshoots-and-retransmits-never-amplify", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		// Handshake SYN-ACK (ISS=1000)
		syn := makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55000, 1000, 0x12, 0, 0)
		if ret := vm.run(t, syn); ret != tcActUnspec {
			t.Fatalf("expected TC_ACT_UNSPEC, got %d", ret)
		}
		if len(vm.clones) != 1 || vm.clones[0].Tstamp != vm.nowNs+10_000_000 || (vm.clones[0].Mark&firstPktDupMarkBit) == 0 {
			t.Fatalf("unexpected SYN-ACK clone: %+v", vm.clones)
		}
		if syn.Mark != 0 || syn.Tstamp != 0 {
			t.Fatalf("original skb metadata was not restored: mark=%x tstamp=%d", syn.Mark, syn.Tstamp)
		}

		// Send 20 consecutive 1448B segments: 11*1448=15928 <= 16384, 12th ends at 17376 > 16384 => MUST STOP AT 11!
		seq := uint32(1001)
		for i := 0; i < 20; i++ {
			pkt := makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55000, seq, 0x18, 1448, 0)
			vm.run(t, pkt)
			seq += 1448
		}
		// 1 SYN-ACK + 11 data segments = 12 total clones (15,928 data bytes <= 16,384!)
		if len(vm.clones) != 12 {
			t.Fatalf("expected 12 clones (1 SYN-ACK + 11 data segments <= 16KiB), got %d", len(vm.clones))
		}

		// Retransmit the exact first data segment 10 times => MUST produce 0 extra clones!
		for i := 0; i < 10; i++ {
			pkt := makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55000, 1001, 0x18, 1448, 0)
			vm.run(t, pkt)
		}
		if len(vm.clones) != 12 {
			t.Fatalf("retransmissions amplified clones to %d (want 12)", len(vm.clones))
		}
	})

	t.Run("55-repeated-synack-capped-at-3-without-reset", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		for i := 0; i < 55; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55001, 5000, 0x12, 0, 0))
		}
		if len(vm.clones) != 3 {
			t.Fatalf("55 identical SYN-ACKs produced %d clones, want capped at 3", len(vm.clones))
		}
	})

	t.Run("47-clone-failures-do-not-exhaust-flow-budget", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55002, 1000, 0x12, 0, 0))
		vm.cloneReturn = -12 // -ENOMEM
		for i := 0; i < 47; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55002, 1001, 0x18, 1000, 0))
		}
		stats := decodeFirstPacketCounters(vm.stats)
		if stats.CloneErrors != 47 || len(vm.clones) != 1 {
			t.Fatalf("expected 47 clone errors & 1 success, got errors=%d clones=%d", stats.CloneErrors, len(vm.clones))
		}
		// Now clone succeeds -> flow budget must NOT have been burned by prior failures!
		vm.cloneReturn = 0
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55002, 1001, 0x18, 1000, 0))
		if len(vm.clones) != 2 {
			t.Fatalf("valid segment after failures should still clone, got %d clones", len(vm.clones))
		}
	})

	t.Run("near-uint32-wrap-works-but-expired-4GiB-wrap-blocked", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		nearMax := uint32(0xFFFF_FE00)
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55003, nearMax, 0x12, 0, 0))
		// Legitimate wrap right after handshake (within TTL) -> MUST succeed!
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55003, nearMax+1, 0x18, 1000, 0))
		if len(vm.clones) != 2 {
			t.Fatalf("legitimate near-uint32-max wrap failed: clones=%d", len(vm.clones))
		}
		// Advance clock past 3s TTL (simulating 4 GiB transfer wrapping back to nearMax+1001) -> MUST skip & delete flow!
		vm.nowNs += 4_000_000_000
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55003, nearMax+1001, 0x18, 1000, 0))
		if len(vm.clones) != 2 || len(vm.flows) != 0 {
			t.Fatalf("expired flow re-triggered or not cleaned: clones=%d flows=%d", len(vm.clones), len(vm.flows))
		}
	})

	t.Run("zero-node-budget-and-protection-suppress-copies", func(t *testing.T) {
		zeroBudget := baseCfg
		zeroBudget.BudgetBytesPerSec = 0
		vm := newSimBPFVM(t, zeroBudget, 39443)
		ret := vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55004, 1000, 0x12, 0, 0))
		stats := decodeFirstPacketCounters(vm.stats)
		if ret != tcActUnspec || len(vm.clones) != 0 || stats.BudgetSkipped != 1 {
			t.Fatalf("zero budget must produce 0 clones and 1 budget_skip, got ret=%d clones=%d skip=%d", ret, len(vm.clones), stats.BudgetSkipped)
		}

		// Protection mode (DataEnabled=0): handshake duplicates, data does NOT!
		protCfg := baseCfg
		protCfg.DataEnabled = 0
		vm2 := newSimBPFVM(t, protCfg, 39443)
		vm2.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55005, 1000, 0x12, 0, 0))
		vm2.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55005, 1001, 0x18, 1000, 0))
		if len(vm2.clones) != 1 {
			t.Fatalf("protection mode should suppress data clones, got %d", len(vm2.clones))
		}
	})

	t.Run("flow-key-isolates-srcIP-and-IPv4-vs-IPv6-and-skips-fragments", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		// Same dst/sport/dport, different local src IP -> distinct flows!
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55006, 1000, 0x12, 0, 0))
		vm.run(t, makeIPv4TCPPacket("10.0.0.2", "203.0.113.5", 39443, 55006, 2000, 0x12, 0, 0))
		// IPv6 with embedded-like prefix bytes -> distinct family!
		vm.run(t, makeIPv6TCPPacket("2001:db8::1", "2001:db8::2", 39443, 55006, 3000, 0x12, 0))
		if len(vm.flows) != 3 || len(vm.clones) != 3 {
			t.Fatalf("expected 3 isolated flows & 3 clones, got flows=%d clones=%d", len(vm.flows), len(vm.clones))
		}
		// IPv4 fragment (MF bit 0x2000 set) -> skipped and counted in parse_skipped!
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55006, 1001, 0x18, 1000, 0x2000))
		if len(vm.clones) != 3 || decodeFirstPacketCounters(vm.stats).ParseSkipped != 1 {
			t.Fatalf("IPv4 fragment must be skipped, clones=%d stats=%+v", len(vm.clones), decodeFirstPacketCounters(vm.stats))
		}
	})

	// B05 + M01 regressions from Round 2 Audit:
	t.Run("M01-four-4096B-segments-from-ISS+1-all-fit-16384B", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55010, 1000, 0x12, 0, 0))
		seq := uint32(1001)
		for i := 0; i < 4; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55010, seq, 0x18, 4096, 0))
			seq += 4096
		}
		// 5th segment starts at rel_start=16384 -> MUST NOT clone!
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55010, seq, 0x18, 100, 0))
		if len(vm.clones) != 5 { // 1 SYN-ACK + 4 x 4096B = 5
			t.Fatalf("expected 5 clones (1 SYN-ACK + 4x4096B=16384B), got %d", len(vm.clones))
		}
	})

	t.Run("M01-1byte-sliding-overlap-amplification-blocked", func(t *testing.T) {
		vm := newSimBPFVM(t, baseCfg, 39443)
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55011, 1000, 0x12, 0, 0))
		// First 1000B segment covers [0..1000) -> clones.
		// Next 14 segments slide by 1 byte each ([1..1001), [2..1002), ...) -> ALL overlap -> MUST be blocked!
		for i := uint32(0); i < 15; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55011, 1001+i, 0x18, 1000, 0))
		}
		if len(vm.clones) != 2 { // 1 SYN-ACK + 1 non-overlapping data segment ONLY!
			t.Fatalf("sliding 1-byte overlap amplified clones to %d (want 2)", len(vm.clones))
		}
	})

	t.Run("F11-payload-bearing-synack-never-duplicated-in-normal-or-protection-mode", func(t *testing.T) {
		// Reproduces F11 counterexamples: 4 x 6144B payload SYN-ACK, and 1024B payload SYN-ACK + data.
		vm := newSimBPFVM(t, baseCfg, 39443)
		for i := 0; i < 4; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55020, 1000, 0x12, 6144, 0))
		}
		if len(vm.clones) != 0 {
			t.Fatalf("F11: payload-bearing 6144B SYN-ACK produced %d clones, want 0", len(vm.clones))
		}
		// 1024B payload SYN-ACK followed by same data segment -> 0 clones (no stale flow created).
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55021, 2000, 0x12, 1024, 0))
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55021, 2001, 0x18, 1024, 0))
		if len(vm.clones) != 0 {
			t.Fatalf("F11: payload SYN-ACK + data produced %d clones, want 0", len(vm.clones))
		}

		// Protection mode: 0-payload SYN-ACK still clones, payload SYN-ACK does not.
		protCfg := baseCfg
		protCfg.DataEnabled = 0
		vm2 := newSimBPFVM(t, protCfg, 39443)
		vm2.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55012, 1000, 0x12, 512, 0))
		if len(vm2.clones) != 0 {
			t.Fatalf("payload-bearing SYN-ACK cloned during protection: %d", len(vm2.clones))
		}
		vm2.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55013, 1000, 0x12, 0, 0))
		if len(vm2.clones) != 1 {
			t.Fatalf("0-payload SYN-ACK should still clone during protection, got %d", len(vm2.clones))
		}
	})

	t.Run("B05-low-bandwidth-5Mbps-stays-within-5pct-and-clone-error-refunds-budget", func(t *testing.T) {
		cfg5 := defaultFirstPacketConfig(5, false)
		// 5 Mbps = 625,000 B/s -> 5% = 31,250 B/s (strictly <= 5%!)
		if cfg5.BudgetBytesPerSec != 31250 {
			t.Fatalf("5 Mbps budget = %d B/s, want exact 5%% = 31250", cfg5.BudgetBytesPerSec)
		}
		cfg5Prot := defaultFirstPacketConfig(5, true)
		// Protecting: <= min(16KiB, 2% of 625,000 = 12,500)
		if cfg5Prot.DataEnabled != 0 || cfg5Prot.BudgetBytesPerSec != 12500 {
			t.Fatalf("5 Mbps protecting config = %+v, want DataEnabled=0 Budget=12500", cfg5Prot)
		}

		// Verify clone failure refunds node budget in the SAME second so subsequent valid packet succeeds!
		tightCfg := baseCfg
		tightCfg.BudgetBytesPerSec = 100
		vm := newSimBPFVM(t, tightCfg, 39443)
		vm.cloneReturn = -12
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55014, 1000, 0x12, 0, 0))
		if gotUsed := vm.budgetUsed(uint32(vm.nowNs / 1_000_000_000)); gotUsed != 0 {
			t.Fatalf("clone error did not refund same-second epoch budget: used_bytes=%d", gotUsed)
		}
		vm.cloneReturn = 0
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55014, 1000, 0x12, 0, 0))
		if len(vm.clones) != 1 {
			t.Fatalf("expected clone to succeed after budget refund, got %d", len(vm.clones))
		}
	})

	t.Run("F07-cross-second-rollover-interleaving-never-double-zeroes-or-overshoots", func(t *testing.T) {
		cfg5 := defaultFirstPacketConfig(5, false) // 31,250 B/s; each 0-payload SYN-ACK is 54B
		vm := newSimBPFVM(t, cfg5, 39443)
		// Warm up second 10
		vm.nowNs = 10_000_000_000
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 40000, 1000, 0x12, 0, 0))
		vm.clones = nil

		// Cross into second 11: Packet A misses budget[11]; BEFORE A calls BPF_NOEXIST insert,
		// Packet B runs to completion in second 11 (creates budget[11] and reserves 54B).
		// Then A resumes, gets -EEXIST (does NOT zero B's 54B!), and reserves another 54B -> 108B total!
		vm.nowNs = 11_000_000_000
		interleaved := false
		vm.runWithHook(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 40001, 1000, 0x12, 0, 0), func(ev string, _ int) {
			if ev == "budget_lookup_miss" && !interleaved {
				interleaved = true
				vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 40002, 1000, 0x12, 0, 0))
			}
		})
		if !interleaved {
			t.Fatal("expected budget_lookup_miss interleaving hook to fire")
		}
		if used := vm.budgetUsed(11); used != 108 || len(vm.clones) != 2 {
			t.Fatalf("F07 rollover race: booked=%d clones=%d, want booked=108 clones=2", used, len(vm.clones))
		}
		// Continue filling second 11 -> MUST cap strictly <= 31,250 B (578 * 54 = 31,212 B, NEVER 31,266 B)!
		for i := 0; i < 600; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, uint16(41000+i), 1000, 0x12, 0, 0))
		}
		clonedBytes := uint64(len(vm.clones)) * 54
		if clonedBytes > cfg5.BudgetBytesPerSec || vm.budgetUsed(11) != clonedBytes {
			t.Fatalf("F07 budget overshoot: clonedBytes=%d booked=%d cap=%d", clonedBytes, vm.budgetUsed(11), cfg5.BudgetBytesPerSec)
		}
	})

	t.Run("F07-old-second-clone-error-refund-never-subtracts-from-new-second", func(t *testing.T) {
		cfg5 := defaultFirstPacketConfig(5, false) // 31,250 B/s
		vm := newSimBPFVM(t, cfg5, 39443)
		vm.nowNs = 10_000_000_000

		// Packet A starts in second 10, reserves 54B in budget[10], then BEFORE clone returns
		// clock advances to second 11 and Packet B succeeds in second 11 (budget[11]=54B).
		// Packet A's clone then fails (-12) and refunds ONLY budget[10], leaving budget[11]=54B intact!
		interleaved := false
		vm.runWithHook(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 42001, 1000, 0x12, 0, 0), func(ev string, _ int) {
			if ev == "before_clone_return" && !interleaved {
				interleaved = true
				vm.nowNs = 11_000_000_000
				vm.cloneReturn = 0
				vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 42002, 1000, 0x12, 0, 0))
				vm.cloneReturn = -12 // Now Packet A's clone fails!
			}
		})
		if !interleaved {
			t.Fatal("expected before_clone_return interleaving hook to fire")
		}
		if vm.budgetUsed(10) != 0 {
			t.Fatalf("old second 10 should be refunded back to 0, got %d", vm.budgetUsed(10))
		}
		if vm.budgetUsed(11) != 54 || len(vm.clones) != 1 {
			t.Fatalf("F07 cross-second refund corrupted second 11: booked11=%d clones=%d, want 54 / 1", vm.budgetUsed(11), len(vm.clones))
		}
		// Fill second 11 to verify strict cap <= 31,250 B!
		vm.cloneReturn = 0
		for i := 0; i < 600; i++ {
			vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, uint16(43000+i), 1000, 0x12, 0, 0))
		}
		clonedBytes := uint64(len(vm.clones)) * 54
		if clonedBytes > cfg5.BudgetBytesPerSec || vm.budgetUsed(11) != clonedBytes {
			t.Fatalf("F07 cross-second overshoot: clonedBytes=%d booked11=%d cap=%d", clonedBytes, vm.budgetUsed(11), cfg5.BudgetBytesPerSec)
		}
	})
}

// --- Fake-kernel state machine tests for B06 (all 7 audit acceptance scenarios!) ---

type fakeKernel struct {
	nextProgID  uint32
	links       []firstPktLinkDesc
	filters     map[int][]firstPktFilterDesc
	alivePIDs   map[int]bool
	failList    error
	failDel     error
	failConfig  error
	failStats   error
	failPutPort map[uint32]error
	failDelPort map[uint32]error
	delCalls    int
}

func newFakeKernel() *fakeKernel {
	return &fakeKernel{
		nextProgID:  100,
		links:       []firstPktLinkDesc{{Index: 2, Name: "eth0", HasFQ: true}},
		filters:     make(map[int][]firstPktFilterDesc),
		alivePIDs:   make(map[int]bool),
		failPutPort: make(map[uint32]error),
		failDelPort: make(map[uint32]error),
	}
}

type fakeFirstPktBackend struct {
	k          *fakeKernel
	pid        int
	isRoot     bool
	loadedFD   int
	loadedID   uint32
	portsMap   map[uint32]struct{}
	lastConfig firstPacketRuntimeConfig
	closed     bool
}

func newFakeBackend(k *fakeKernel, pid int) *fakeFirstPktBackend {
	k.alivePIDs[pid] = true
	return &fakeFirstPktBackend{
		k:        k,
		pid:      pid,
		isRoot:   true,
		loadedFD: -1,
		portsMap: make(map[uint32]struct{}),
	}
}

func (b *fakeFirstPktBackend) IsRoot() bool              { return b.isRoot }
func (b *fakeFirstPktBackend) PID() int                  { return b.pid }
func (b *fakeFirstPktBackend) ProcessAlive(pid int) bool { return b.k.alivePIDs[pid] }
func (b *fakeFirstPktBackend) EnsureClsact(int) error    { return nil }
func (b *fakeFirstPktBackend) ReadStats() (firstPacketCounters, error) {
	return firstPacketCounters{}, b.k.failStats
}

func (b *fakeFirstPktBackend) DiscoverDefaultLinks() ([]firstPktLinkDesc, error) {
	return append([]firstPktLinkDesc(nil), b.k.links...), nil
}

func (b *fakeFirstPktBackend) ListFilters(linkIndex int) ([]firstPktFilterDesc, error) {
	if b.k.failList != nil {
		return nil, b.k.failList
	}
	return append([]firstPktFilterDesc(nil), b.k.filters[linkIndex]...), nil
}

func (b *fakeFirstPktBackend) LoadProgram(string) (int, uint32, error) {
	b.k.nextProgID++
	b.loadedFD = int(b.k.nextProgID)
	b.loadedID = b.k.nextProgID
	b.closed = false
	b.portsMap = make(map[uint32]struct{})
	return b.loadedFD, b.loadedID, nil
}

func (b *fakeFirstPktBackend) FilterAdd(linkIndex int, _ int, progID uint32) error {
	b.k.filters[linkIndex] = append(b.k.filters[linkIndex], firstPktFilterDesc{
		LinkIndex: linkIndex,
		Priority:  firstPktTCPrio,
		Handle:    firstPktTCHandle,
		Name:      firstPktFilterName,
		ProgID:    progID,
		Type:      "bpf",
	})
	return nil
}

// F08: Match real Linux netlink@v1.3.1 FilterDel behavior (matches ONLY Priority+Handle,
// NOT TCA_BPF_ID!) so tests catch any unsafe blind-delete when ListFilters fails.
func (b *fakeFirstPktBackend) FilterDel(linkIndex int, flt firstPktFilterDesc) error {
	b.k.delCalls++
	if b.k.failDel != nil {
		return b.k.failDel
	}
	cur := b.k.filters[linkIndex]
	next := cur[:0]
	for _, f := range cur {
		if f.Priority == flt.Priority && f.Handle == flt.Handle {
			continue
		}
		next = append(next, f)
	}
	b.k.filters[linkIndex] = next
	return nil
}

func (b *fakeFirstPktBackend) WriteConfig(cfg firstPacketRuntimeConfig) error {
	if b.k.failConfig != nil {
		return b.k.failConfig
	}
	b.lastConfig = cfg
	return nil
}

func (b *fakeFirstPktBackend) PutPort(port uint32) error {
	if err := b.k.failPutPort[port]; err != nil {
		return err
	}
	b.portsMap[port] = struct{}{}
	return nil
}

func (b *fakeFirstPktBackend) DeletePort(port uint32) error {
	if err := b.k.failDelPort[port]; err != nil {
		return err
	}
	delete(b.portsMap, port)
	return nil
}

func (b *fakeFirstPktBackend) CloseRuntime() {
	b.loadedFD = -1
	b.loadedID = 0
	b.closed = true
	clear(b.portsMap)
}

func TestAuditB06_FakeKernelAllSevenScenarios(t *testing.T) {
	t.Run("1-dual-instance-disable-never-deletes-live-sibling", func(t *testing.T) {
		k := newFakeKernel()
		dirA := t.TempDir()
		dirB := t.TempDir()
		beA := newFakeBackend(k, 1001)
		beB := newFakeBackend(k, 1002)
		accA := newFirstPacketAcceleratorWithBackend(dirA, beA)
		accB := newFirstPacketAcceleratorWithBackend(dirB, beB)

		accA.Sync(true, []int{20001}, 100, false, "")
		if !accA.Stats().Active || len(k.filters[2]) != 1 {
			t.Fatalf("instance A failed to attach: stats=%+v filters=%+v", accA.Stats(), k.filters[2])
		}
		progA := k.filters[2][0].ProgID

		// Instance B disables first-packet -> MUST NOT delete A's filter!
		accB.Sync(false, nil, 0, false, "")
		if len(k.filters[2]) != 1 || k.filters[2][0].ProgID != progA {
			t.Fatalf("instance B deleted live instance A's TC filter! filters=%+v", k.filters[2])
		}

		// Instance B tries to enable on same interface -> MUST conflict and NOT overwrite A!
		accB.Sync(true, []int{20002}, 100, false, "")
		if accB.Stats().Active || !accB.Stats().Degraded || len(k.filters[2]) != 1 || k.filters[2][0].ProgID != progA {
			t.Fatalf("instance B overwrote live instance A: statsB=%+v filters=%+v", accB.Stats(), k.filters[2])
		}

		// Simulate SIGKILL of A (process 1001 dies), restart A in dirA -> cleans up ONLY progA!
		k.alivePIDs[1001] = false
		accARestart := newFirstPacketAcceleratorWithBackend(dirA, newFakeBackend(k, 1003))
		accARestart.Sync(false, nil, 0, false, "")
		if len(k.filters[2]) != 0 {
			t.Fatalf("dead-PID crash recovery failed to sweep progA: %+v", k.filters[2])
		}
		if _, err := os.Stat(filepath.Join(dirA, firstPktOwnerFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owner record should be removed after clean orphan sweep: %v", err)
		}
	})

	t.Run("2-third-party-replacement-detected-and-preserved", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 2001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{20001}, 100, false, "")

		// Third party replaces our filter with a foreign u32 filter at (prio=4219, handle=1).
		k.filters[2] = []firstPktFilterDesc{{
			LinkIndex: 2, Priority: firstPktTCPrio, Handle: firstPktTCHandle, Type: "u32",
		}}
		acc.Sync(true, []int{20001}, 100, false, "")
		st := acc.Stats()
		if st.Active || !st.Degraded || !strings.Contains(st.LastError, "冲突") {
			t.Fatalf("expected conflict after third-party replacement, got %+v", st)
		}
		if len(k.filters[2]) != 1 || k.filters[2][0].Type != "u32" {
			t.Fatalf("third-party filter was modified or deleted: %+v", k.filters[2])
		}
	})

	t.Run("3-filter-del-refused-disarms-budget-retains-residual-and-retries", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 3001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{20001, 20002}, 100, false, "")

		k.failDel = errors.New("EPERM")
		acc.Sync(false, nil, 0, false, "")
		st := acc.Stats()
		if !st.Active || !st.Degraded || !strings.Contains(st.LastError, "可能残留") {
			t.Fatalf("failed detach must remain Active+Degraded with residual error, got %+v", st)
		}
		if be.lastConfig.BudgetBytesPerSec != 0 || be.lastConfig.DataEnabled != 0 || len(be.portsMap) != 0 {
			t.Fatalf("failed detach must disarm budget=0 and clear ports first: cfg=%+v ports=%v", be.lastConfig, be.portsMap)
		}
		if be.closed {
			t.Fatal("FDs must NOT be closed while residual filter remains in kernel")
		}

		// Recovery once FilterDel succeeds:
		k.failDel = nil
		acc.Sync(false, nil, 0, false, "")
		st = acc.Stats()
		if st.Active || st.Degraded || st.LastError != "" || len(k.filters[2]) != 0 || !be.closed {
			t.Fatalf("expected clean detach recovery, got stats=%+v filters=%+v closed=%v", st, k.filters[2], be.closed)
		}
	})

	t.Run("4-list-filters-failure-never-blind-deletes-replaced-third-party-filter", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 4001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{20001}, 100, false, "")

		// Third party replaces our filter at (prio=4219, handle=1) AND ListFilters fails!
		k.filters[2] = []firstPktFilterDesc{{
			LinkIndex: 2, Priority: firstPktTCPrio, Handle: firstPktTCHandle, Type: "u32",
		}}
		k.failList = errors.New("ENOBUFS")
		acc.Sync(false, nil, 0, false, "")
		if k.delCalls != 0 {
			t.Fatalf("F08: detachLocked must NEVER blind-call FilterDel when ListFilters fails (delCalls=%d)", k.delCalls)
		}
		if len(k.filters[2]) != 1 || k.filters[2][0].Type != "u32" {
			t.Fatalf("F08: third-party filter was deleted when ListFilters failed: %+v", k.filters[2])
		}
		if !acc.Stats().Active || !acc.Stats().Degraded || be.lastConfig.BudgetBytesPerSec != 0 || len(be.portsMap) != 0 {
			t.Fatalf("F08: list error must disarm budget=0/ports=0 and keep residual degraded state: stats=%+v cfg=%+v", acc.Stats(), be.lastConfig)
		}
	})

	t.Run("5-egress-interface-change-migrates-cleanly", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 5001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{20001}, 100, false, "")
		if len(k.filters[2]) != 1 {
			t.Fatalf("expected attached on eth0(2), got %+v", k.filters)
		}

		// Default route switches from eth0(2) -> eth1(3).
		k.links = []firstPktLinkDesc{{Index: 3, Name: "eth1", HasFQ: true}}
		acc.Sync(true, []int{20001}, 100, false, "")
		if len(k.filters[2]) != 0 || len(k.filters[3]) != 1 {
			t.Fatalf("expected migration eth0->eth1, got filters=%+v", k.filters)
		}
		if st := acc.Stats(); !st.Active || st.Degraded || len(st.Ifaces) != 1 || st.Ifaces[0] != "eth1" {
			t.Fatalf("unexpected migrated stats: %+v", st)
		}
	})

	t.Run("6-1025-ports-evicts-stale-ports-first-then-caps-at-1024", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 6001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{10001, 10002}, 100, false, "")

		ports := make([]int, 1025)
		for i := range ports {
			ports[i] = 20001 + i
		}
		acc.Sync(true, ports, 100, false, "")
		st := acc.Stats()
		if !st.Active || !st.Degraded || st.ActivePortCount != firstPktPortsMapMaxEntries {
			t.Fatalf("expected active+degraded with 1024 ports, got %+v", st)
		}
		if _, stale1 := be.portsMap[10001]; stale1 {
			t.Fatal("stale port 10001 was NOT evicted when desired ports exceeded 1024!")
		}
		if _, stale2 := be.portsMap[10002]; stale2 {
			t.Fatal("stale port 10002 was NOT evicted when desired ports exceeded 1024!")
		}
		if len(be.portsMap) != 1024 {
			t.Fatalf("ports_map size = %d, want 1024", len(be.portsMap))
		}
	})

	t.Run("7-transient-write-failure-recovers-and-clears-error", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 7001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{20001}, 100, false, "")

		// Simulate budget update failure (B05).
		k.failConfig = errors.New("EAGAIN")
		if err := acc.UpdateRuntimeBudget(80, true); err == nil {
			t.Fatal("expected UpdateRuntimeBudget to surface write error")
		}
		if st := acc.Stats(); !st.Degraded || st.LastError == "" {
			t.Fatalf("expected degraded after budget write error, got %+v", st)
		}

		// --- 紧缩写入失败时旧端口不能继续复制，恢复后必须重新挂载 ---
		if len(k.filters[2]) != 0 || !acc.NeedsFullResync() {
			t.Fatal("保护写入失败后旧规则仍可复制")
		}
		k.failConfig = nil
		acc.Sync(true, []int{20001}, 80, true, "")
		if !acc.Stats().Active || be.lastConfig.DataEnabled != 0 {
			t.Fatal("保护配置未恢复")
		}
		if st := acc.Stats(); st.Degraded || st.LastError != "" {
			t.Fatalf("expected error cleared after recovery, got %+v", st)
		}
	})

	t.Run("8-F08-row1-config-write-fail-during-port-change-not-cleared-by-budget-update", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 8001)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{1111}, 100, false, "")

		// Switch ports 1111 -> 2222 while WriteConfig fails.
		k.failConfig = errors.New("EIO")
		acc.Sync(true, []int{2222}, 100, false, "")
		if !acc.Stats().Degraded {
			t.Fatalf("expected degraded after WriteConfig failure during port switch, got %+v", acc.Stats())
		}

		// WriteConfig recovers, ONLY UpdateRuntimeBudget runs -> MUST NOT clear degraded or pretend 2222 is synced!
		k.failConfig = nil
		_ = acc.UpdateRuntimeBudget(80, true)
		if st := acc.Stats(); !st.Degraded || st.LastError == "" {
			t.Fatalf("F08 row 1: UpdateRuntimeBudget wrongly cleared degraded state while ports still drifted (ports=%v): %+v", be.portsMap, st)
		}
		// Full Sync reconciles 2222 and clears degraded cleanly.
		acc.Sync(true, []int{2222}, 80, true, "")
		if st := acc.Stats(); st.Degraded || st.ActivePortCount != 1 {
			t.Fatalf("expected clean recovery after full Sync, got %+v", st)
		}
	})

	t.Run("9-F08-row2-and-row3-failed-detach-cannot-be-rearmed-by-budget-update", func(t *testing.T) {
		// Row 2: FilterDel fails, ports cleared -> UpdateRuntimeBudget(80, false) MUST keep budget=0 & degraded!
		k := newFakeKernel()
		be := newFakeBackend(k, 8002)
		acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
		acc.Sync(true, []int{1111}, 100, false, "")

		k.failDel = errors.New("EPERM")
		acc.Sync(false, nil, 0, false, "")
		_ = acc.UpdateRuntimeBudget(80, false)
		if be.lastConfig.BudgetBytesPerSec != 0 || be.lastConfig.DataEnabled != 0 || !acc.Stats().Degraded {
			t.Fatalf("F08 row 2: UpdateRuntimeBudget re-armed failed detach! cfg=%+v stats=%+v", be.lastConfig, acc.Stats())
		}

		// Row 3: BOTH FilterDel AND DeletePort fail (port 1111 still in map, initial budget=0 succeeded) ->
		// UpdateRuntimeBudget(80, false) MUST keep budget=0, DataEnabled=0, Degraded=true!
		k2 := newFakeKernel()
		be2 := newFakeBackend(k2, 8003)
		acc2 := newFirstPacketAcceleratorWithBackend(t.TempDir(), be2)
		acc2.Sync(true, []int{1111}, 100, false, "")
		k2.failDel = errors.New("EPERM")
		k2.failDelPort[1111] = errors.New("EBUSY")
		acc2.Sync(false, nil, 0, false, "")
		_ = acc2.UpdateRuntimeBudget(80, false)
		if be2.lastConfig.BudgetBytesPerSec != 0 || be2.lastConfig.DataEnabled != 0 || !acc2.Stats().Degraded {
			t.Fatalf("F08 row 3: UpdateRuntimeBudget re-enabled live duplication on failed detach! cfg=%+v ports=%v stats=%+v", be2.lastConfig, be2.portsMap, acc2.Stats())
		}
	})

	t.Run("10-F08-owner-file-write-error-surfaced-and-F14-close-permanently-fences", func(t *testing.T) {
		k := newFakeKernel()
		be := newFakeBackend(k, 8004)
		// Place a regular file where dataDir is expected so MkdirAll/WriteFile fails deterministically!
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		acc := newFirstPacketAcceleratorWithBackend(blockingFile, be)
		acc.Sync(true, []int{20001}, 100, false, "")
		if st := acc.Stats(); !st.Degraded || !strings.Contains(st.LastError, "归属") {
			t.Fatalf("F08: owner file write error must be surfaced as degraded, got %+v", st)
		}

		// F14: After Close(), late Sync and UpdateRuntimeBudget MUST NOT re-attach or re-arm!
		acc.Close()
		if len(k.filters[2]) != 0 || acc.Stats().Active {
			t.Fatalf("Close() did not detach filter: filters=%+v stats=%+v", k.filters[2], acc.Stats())
		}
		acc.Sync(true, []int{20001}, 100, false, "")
		_ = acc.UpdateRuntimeBudget(100, false)
		if len(k.filters[2]) != 0 || acc.Stats().Active {
			t.Fatalf("F14: late Sync/UpdateRuntimeBudget after Close() re-attached filter! filters=%+v stats=%+v", k.filters[2], acc.Stats())
		}
	})

	t.Run("11-R04-all-three-port-switch-faults-silence-old-port-and-return-error", func(t *testing.T) {
		runFaultCase := func(t *testing.T, name string, inject func(k *fakeKernel), clearFault func(k *fakeKernel)) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				k := newFakeKernel()
				be := newFakeBackend(k, 8100)
				acc := newFirstPacketAcceleratorWithBackend(t.TempDir(), be)
				acc.Sync(true, []int{1111}, 100, false, "")
				if st := acc.Stats(); !st.Active || st.Degraded {
					t.Fatalf("initial enable failed: %+v", st)
				}

				inject(k)
				acc.Sync(true, []int{2222}, 80, false, "")
				st := acc.Stats()
				if !st.Degraded {
					t.Fatalf("R04 %s: expected degraded after fault, got %+v", name, st)
				}

				// Restore config writes and call UpdateRuntimeBudget(10, true) for S13 protection.
				k.failConfig = nil
				err := acc.UpdateRuntimeBudget(10, true)
				if st.Active && err == nil {
					t.Fatalf("R04 %s: UpdateRuntimeBudget MUST return non-nil error while attached & disarmed", name)
				}

				// --- 直接回放模拟内核留下的白名单与预算 ---
				replay := func() *simBPFVM {
					var ports []uint16
					for port := range be.portsMap {
						ports = append(ports, uint16(port))
					}
					vm := newSimBPFVM(t, be.lastConfig, ports...)
					for _, port := range []uint16{1111, 2222} {
						vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", port, 44300, 1000, 0x12, 0, 0))
						vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", port, 44300, 1001, 0x18, 1024, 0))
					}
					return vm
				}
				if st.Active {
					vm := replay()
					if len(vm.clones) != 0 {
						t.Fatalf("R04 %s: degraded/drifted filter MUST produce 0 clones (old port 1111 leaked!), got %d clones (ports=%v cfg=%+v)",
							name, len(vm.clones), be.portsMap, be.lastConfig)
					}
				}
				if name == "delete-old-port-fails" {
					if _, addedNew := be.portsMap[2222]; addedNew {
						t.Fatalf("R04 %s: MUST NOT add new port 2222 when removing old port 1111 failed! ports=%v", name, be.portsMap)
					}
				}

				// Clear fault and verify full Sync recovers cleanly onto ONLY port 2222, then protection blocks data clones.
				clearFault(k)
				acc.Sync(true, []int{2222}, 80, false, "")
				if err := acc.UpdateRuntimeBudget(10, true); err != nil {
					t.Fatalf("R04 %s: recovery UpdateRuntimeBudget failed: %v", name, err)
				}
				if stRec := acc.Stats(); stRec.Degraded || !stRec.Active || stRec.ActivePortCount != 1 {
					t.Fatalf("R04 %s: expected clean recovery on port 2222, got %+v", name, stRec)
				}
				if _, hasOld := be.portsMap[1111]; hasOld {
					t.Fatalf("R04 %s: stale port 1111 remained after recovery: %v", name, be.portsMap)
				}
				if _, hasNew := be.portsMap[2222]; !hasNew {
					t.Fatalf("R04 %s: new port 2222 missing after recovery: %v", name, be.portsMap)
				}
				vmRec := replay()
				if len(vmRec.clones) != 1 {
					t.Fatalf("R04 %s: recovered protected port 2222 should clone ONLY 1 SYN-ACK (0 data, 0 on 1111), got %d clones", name, len(vmRec.clones))
				}
			})
		}

		runFaultCase(t, "write-config-fails", func(k *fakeKernel) { k.failConfig = errors.New("EIO") }, func(k *fakeKernel) { k.failConfig = nil })
		runFaultCase(t, "delete-old-port-fails", func(k *fakeKernel) { k.failDelPort[1111] = errors.New("EBUSY") }, func(k *fakeKernel) { delete(k.failDelPort, 1111) })
		runFaultCase(t, "put-new-port-fails", func(k *fakeKernel) { k.failPutPort[2222] = errors.New("ENOSPC") }, func(k *fakeKernel) { delete(k.failPutPort, 2222) })
	})
}

func TestRound4_R10_ConcurrentSameFlowOverlapStaysWithin16KiB(t *testing.T) {
	// --- 四段分别在复制返回前重入，重复段不能占用后续段的额度 ---
	segment := func(seq uint32) *simSKB {
		return makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55000, seq, 0x18, 4096, 0)
	}
	newFlow := func() *simBPFVM {
		vm := newSimBPFVM(t, defaultFirstPacketConfig(100, false), 39443)
		vm.run(t, makeIPv4TCPPacket("10.0.0.1", "203.0.113.5", 39443, 55000, 1000, 0x12, 0, 0))
		return vm
	}
	for overlap := 0; overlap < 4; overlap++ {
		vm := newFlow()
		reentered := false
		for i := 0; i < 4; i++ {
			seq := uint32(1001 + i*4096)
			vm.runWithHook(t, segment(seq), func(stage string, _ int) {
				if i == overlap && stage == "before_clone_return" && !reentered {
					reentered = true
					vm.run(t, segment(seq))
				}
			})
			if len(vm.clones) != i+2 {
				t.Fatalf("第 %d 段重入，第 %d 段后副本数为 %d", overlap+1, i+1, len(vm.clones))
			}
		}
		if !reentered || len(vm.flows) != 1 {
			t.Fatal("重入回放未覆盖单流")
		}
		for _, fv := range vm.flows {
			if binary.LittleEndian.Uint32(fv[4:]) != 5 || binary.LittleEndian.Uint32(fv[8:]) != 16384 ||
				binary.LittleEndian.Uint32(fv[12:]) != 16384 || binary.LittleEndian.Uint32(fv[24:]) != 0 {
				t.Fatalf("第 %d 段重入后流状态错误 %x", overlap+1, fv)
			}
		}
	}

	// --- 复制失败要释放名额，允许同一段再次尝试 ---
	vm2 := newFlow()
	vm2.run(t, segment(1001))
	vm2.cloneReturn = -1
	vm2.run(t, segment(5097))
	vm2.cloneReturn = 0
	for _, fv := range vm2.flows {
		if dupPkts := binary.LittleEndian.Uint32(fv[4:8]); dupPkts != 2 {
			t.Fatalf("R10: clone failure did not refund flow.dup_pkts (got %d, want 2)", dupPkts)
		}
		if dupBytes := binary.LittleEndian.Uint32(fv[8:12]); dupBytes != 4096 {
			t.Fatalf("R10: clone failure did not refund flow.dup_bytes (got %d, want 4096)", dupBytes)
		}
	}
	// Retry of segment 2 succeeds cleanly!
	vm2.run(t, segment(5097))
	if len(vm2.clones) != 3 {
		t.Fatalf("R10: retry after clone error refund should succeed (want 3 clones, got %d)", len(vm2.clones))
	}
}

func TestFirstPacketBudgetFailureAndHandoff(t *testing.T) {
	k := newFakeKernel()
	dir := t.TempDir()
	create := func() *firstPacketAccelerator {
		return newFirstPacketAcceleratorWithBackend(dir, newFakeBackend(k, 1234))
	}
	acc := create()
	ports := []int{10001}
	acc.Sync(true, ports, 100, false, "")
	if st := acc.Stats(); !st.StatsReady || st.AttachedAt == "" {
		t.Fatal("挂载后应能区分零副本与无样本")
	}
	k.failStats = errors.New("EIO")
	if st := acc.Stats(); st.StatsReady || !st.Active {
		t.Fatal("读取失败不应误报为零副本或停用")
	}
	k.failStats = nil
	k.failConfig = errors.New("EIO")
	acc.Sync(true, ports, 5, true, "")
	if len(k.filters[2]) != 0 || !acc.NeedsFullResync() {
		t.Fatal("同端口降额失败后仍有旧规则")
	}
	k.failConfig = nil
	acc.Sync(true, ports, 5, true, "")
	if !acc.Stats().Active {
		t.Fatal("恢复挂载失败")
	}
	// --- 同一 PID 不代表可以接管仍在运行的实例 ---
	other := create()
	other.Sync(false, nil, 0, false, "")
	if len(k.filters[2]) != 1 {
		t.Fatal("活跃实例的规则被误清理")
	}
	other.Close()
	k.failDel = errors.New("busy")
	acc.Close()
	k.failDel = nil
	next := create()
	defer next.Close()
	next.Sync(true, ports, 5, true, "")
	if st := next.Stats(); !st.Active || st.Degraded || len(k.filters[2]) != 1 {
		t.Fatalf("同进程重建失败 %+v", st)
	}
}
