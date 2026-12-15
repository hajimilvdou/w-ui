package brutal

import (
	"encoding/binary"
	"fmt"
	"math"
)

const (
	// TC egress filter identity owned exclusively by W-UI's built-in first-packet dual-send hook.
	// Cleanup & conflict detection require exact (priority + handle + name) match.
	firstPktTCPrio     = 4219
	firstPktTCHandle   = 1
	firstPktFilterName = "wui_firstpkt"

	// Bit 30 of skb->mark tags cloned duplicates so bpf_clone_redirect never re-clones recursively.
	// Positive in signed int32 to avoid sign-extension in BPF immediate ops.
	firstPktDupMarkBit = 0x40000000

	// Conservative defaults per offline audit (K03/K04/7.1):
	// 默认在前 16 KiB 内尝试复制，保护期只处理无载荷握手。
	// capped per flow (max dup pkts, 3s TTL, max 3 SYN-ACK retries) and per node (egress byte/s budget).
	firstPktMaxSkbLen          = 8192
	firstPktDefaultDelayNs     = 10_000_000 // 10ms target EDT offset for sch_fq
	firstPktDefaultWindowBytes = 16384      // 16 KiB safe default window

	firstPktDefaultMaxDupPkts  = 16
	firstPktMaxSynAckDups      = 3
	firstPktDefaultFlowTTLMs   = 3000
	firstPktPortsMapMaxEntries = 1024
	firstPktFlowMapMaxEntries  = 16384
	firstPktBudgetMapEntries   = 64 // F07: LRU hash keyed by 1-second monotonic epoch_id

	// Map binary sizes (all naturally aligned for BPF verifier).
	firstPktFlowKeySize   = 40 // 16B src_ip + 16B dst_ip + 2B sport + 2B dport + 4B family
	firstPktFlowValSize   = 32 // iss, dup_pkts, dup_bytes, max_seq_end, created_ns, data_inflight, pad
	firstPktConfigValSize = 32 // u32 max_window + u32 max_dups + u32 delay_ns + u32 data_on + u64 budget_bps + u32 max_synack + u32 ttl_ms
	firstPktBudgetValSize = 8  // u64 used_bytes (per-second epoch bucket; created atomically via BPF_NOEXIST)
	firstPktStatsValSize  = 48 // 6 x u64 counters
)

// firstPacketRuntimeConfig mirrors the 32-byte BPF config_map value.
type firstPacketRuntimeConfig struct {
	MaxWindowBytes    uint32
	MaxDupPkts        uint32
	DelayNs           uint32
	DataEnabled       uint32 // 1 = enabled, 0 = handshake-only / suppressed during S13 protection
	BudgetBytesPerSec uint64 // 0 = no budget (skip all duplicates cleanly)
	MaxSynAckDups     uint32
	FlowTTLMs         uint32
}

func defaultFirstPacketConfig(poolMbps float64, protecting bool) firstPacketRuntimeConfig {
	// B05: Reserve strictly at most 5% of configured Brutal pool for redundant copies (no 64 KiB/s
	// floor that would exceed 5% on 5~10 Mbps links; 4 KiB/s tiny sanity floor, 10 MiB/s cap).
	// Under S13 anti-collapse protection, disable all data copies (0-payload SYN-ACK only) with
	// at most min(16 KiB/s, 2% of pool).
	budgetBytesPerSec := uint64(0)
	if poolMbps > 0 && !protecting {
		budgetBytesPerSec = uint64(poolMbps * 125_000.0 * 0.05) // exact 5% of pool in bytes/sec
		if budgetBytesPerSec < 4096 {
			budgetBytesPerSec = 4096
		}
		if budgetBytesPerSec > 10*1024*1024 {
			budgetBytesPerSec = 10 * 1024 * 1024
		}
	} else if poolMbps > 0 && protecting {
		// Under congestion protection: handshake-only budget capped at min(16 KiB/s, 2% of pool).
		budgetBytesPerSec = uint64(poolMbps * 125_000.0 * 0.02)
		if budgetBytesPerSec < 2048 {
			budgetBytesPerSec = 2048
		}
		if budgetBytesPerSec > 16*1024 {
			budgetBytesPerSec = 16 * 1024
		}
	}
	dataOn := uint32(1)
	if protecting {
		dataOn = 0
	}
	return firstPacketRuntimeConfig{
		MaxWindowBytes:    firstPktDefaultWindowBytes,
		MaxDupPkts:        firstPktDefaultMaxDupPkts,
		DelayNs:           firstPktDefaultDelayNs,
		DataEnabled:       dataOn,
		BudgetBytesPerSec: budgetBytesPerSec,
		MaxSynAckDups:     firstPktMaxSynAckDups,
		FlowTTLMs:         firstPktDefaultFlowTTLMs,
	}
}

func encodeFirstPacketConfig(c firstPacketRuntimeConfig) [firstPktConfigValSize]byte {
	var b [firstPktConfigValSize]byte
	binary.LittleEndian.PutUint32(b[0:4], c.MaxWindowBytes)
	binary.LittleEndian.PutUint32(b[4:8], c.MaxDupPkts)
	binary.LittleEndian.PutUint32(b[8:12], c.DelayNs)
	binary.LittleEndian.PutUint32(b[12:16], c.DataEnabled)
	binary.LittleEndian.PutUint64(b[16:24], c.BudgetBytesPerSec)
	binary.LittleEndian.PutUint32(b[24:28], c.MaxSynAckDups)
	binary.LittleEndian.PutUint32(b[28:32], c.FlowTTLMs)
	return b
}

// firstPacketCounters mirrors the 48-byte BPF stats_map value.
type firstPacketCounters struct {
	ClonedPkts    uint64
	ClonedBytes   uint64
	CloneErrors   uint64
	BudgetSkipped uint64
	LenSkipped    uint64
	ParseSkipped  uint64
}

func decodeFirstPacketCounters(b [firstPktStatsValSize]byte) firstPacketCounters {
	return firstPacketCounters{
		ClonedPkts:    binary.LittleEndian.Uint64(b[0:8]),
		ClonedBytes:   binary.LittleEndian.Uint64(b[8:16]),
		CloneErrors:   binary.LittleEndian.Uint64(b[16:24]),
		BudgetSkipped: binary.LittleEndian.Uint64(b[24:32]),
		LenSkipped:    binary.LittleEndian.Uint64(b[32:40]),
		ParseSkipped:  binary.LittleEndian.Uint64(b[40:48]),
	}
}

// bpfInsn matches Linux UAPI `struct bpf_insn` (8 bytes, little-endian).
type bpfInsn struct {
	Code uint8
	Regs uint8 // low nibble = dst_reg, high nibble = src_reg
	Off  int16
	Imm  int32
}

// eBPF instruction opcode constants (Linux UAPI <linux/bpf_common.h> & <linux/bpf.h>).
const (
	bpfLD    = 0x00
	bpfLDX   = 0x01
	bpfSTX   = 0x03
	bpfALU   = 0x04
	bpfJMP   = 0x05
	bpfALU64 = 0x07

	bpfW  = 0x00
	bpfH  = 0x08
	bpfB  = 0x10
	bpfDW = 0x18

	bpfIMM  = 0x00
	bpfMEM  = 0x60
	bpfXADD = 0xc0

	bpfADD  = 0x00
	bpfSUB  = 0x10
	bpfMUL  = 0x20
	bpfDIV  = 0x30
	bpfOR   = 0x40
	bpfAND  = 0x50
	bpfLSH  = 0x60
	bpfRSH  = 0x70
	bpfMOV  = 0xb0
	bpfEND  = 0xd0
	bpfTOBE = 0x08

	bpfK = 0x00
	bpfX = 0x08

	bpfJA   = 0x00
	bpfJEQ  = 0x10
	bpfJGT  = 0x20
	bpfJGE  = 0x30
	bpfJNE  = 0x50
	bpfCALL = 0x80
	bpfEXIT = 0x90
	bpfJLT  = 0xa0
	bpfJLE  = 0xb0
	bpfJSLT = 0xc0
	bpfJSLE = 0xd0

	bpfPseudoMapFD = 1

	bpfNoExist = 1 // BPF_NOEXIST: atomic create-if-absent in hash/LRU hash maps (F07)

	// Linux UAPI BPF helper IDs.
	bpfFuncMapLookupElem = 1
	bpfFuncMapUpdateElem = 2
	bpfFuncMapDeleteElem = 3
	bpfFuncKtimeGetNs    = 5
	bpfFuncCloneRedirect = 13

	// Linux UAPI struct __sk_buff field byte offsets (ABI-frozen).
	skbOffLen      = 0
	skbOffMark     = 8
	skbOffProtocol = 16
	skbOffIfindex  = 40
	skbOffData     = 76
	skbOffDataEnd  = 80
	skbOffTstamp   = 152

	// TC clsact direct-action return value: continue classification to subsequent TC filters!
	tcActUnspec = -1

	// Registers.
	regR0 = 0
	regR1 = 1
	regR2 = 2
	regR3 = 3
	regR4 = 4
	regR6 = 6
	regR7 = 7
	regR8 = 8
	regR9 = 9
	regFP = 10

	// Network-order EtherTypes as stored in little-endian u32 skb->protocol.
	ethPIPv4BE = 0x0008 // htons(0x0800)
	ethPIPv6BE = 0xDD86 // htons(0x86DD)
)

type bpfJumpFixup struct {
	idx   int
	label string
}

type bpfAsm struct {
	insns  []bpfInsn
	labels map[string]int
	fixups []bpfJumpFixup
}

func newBPFAsm() *bpfAsm {
	return &bpfAsm{labels: make(map[string]int, 32)}
}

func (a *bpfAsm) emit(code, dst, src uint8, off int16, imm int32) {
	a.insns = append(a.insns, bpfInsn{
		Code: code,
		Regs: (src << 4) | (dst & 0x0f),
		Off:  off,
		Imm:  imm,
	})
}

func (a *bpfAsm) label(name string) {
	a.labels[name] = len(a.insns)
}

func (a *bpfAsm) jmp(code, dst, src uint8, imm int32, target string) {
	a.fixups = append(a.fixups, bpfJumpFixup{idx: len(a.insns), label: target})
	a.emit(code, dst, src, 0, imm)
}

func (a *bpfAsm) ldMapFD(dst uint8, fd int32) {
	a.emit(bpfLD|bpfDW|bpfIMM, dst, bpfPseudoMapFD, 0, fd)
	a.emit(0, 0, 0, 0, 0)
}

func (a *bpfAsm) finalize() ([]bpfInsn, error) {
	for _, fx := range a.fixups {
		targetIdx, ok := a.labels[fx.label]
		if !ok {
			return nil, fmt.Errorf("undefined BPF label %q", fx.label)
		}
		delta := targetIdx - (fx.idx + 1)
		if delta < math.MinInt16 || delta > math.MaxInt16 {
			return nil, fmt.Errorf("BPF jump offset overflow to %q: %d", fx.label, delta)
		}
		a.insns[fx.idx].Off = int16(delta)
	}
	return a.insns, nil
}

type firstPacketMapFDs struct {
	Ports  int32
	Flows  int32
	Config int32
	Budget int32
	Stats  int32
}

// buildFirstPacketProgram assembles a verifier-safe Linux TC clsact egress eBPF program (Linux >= 5.10,
// zero BTF/CO-RE dependency) with:
//   - TC_ACT_UNSPEC (-1) return on all paths (never truncates downstream TC filters, K01)
//   - 40B 5-tuple+family flow key + IPv4 fragment & TCP doff validation (K09)
//   - Strict per-flow budget: SYN-ACK cap (same ISS never resets), full-segment window check,
//     high-water seq_end retransmit suppression, 3s TTL, debit only on clone success (K03)
//   - Node-level per-second egress byte budget + S13 protection data suppression (K04)
//
// Stack layout (128 bytes, all naturally aligned):
//
//	[fp-40  .. fp-0)   : flow_key (40B: 16B src_ip + 16B dst_ip + 2B sport + 2B dport + 4B family)
//	[fp-44  .. fp-40)  : ports_key (4B: u32 host src_port)
//	[fp-48  .. fp-44)  : zero_key (4B: u32 0)
//	[fp-80  .. fp-48)  : new_flow_val (32B)，其中 fp-64 复用为 saved_now_ns / created_ns
//	[fp-88  .. fp-80)  : saved_orig_tstamp (8B)
//	[fp-92  .. fp-88)  : saved_orig_mark (4B)
//	[fp-96  .. fp-92)  : saved_seq_end (4B)
//	[fp-100 .. fp-96)  : saved_payload_len (4B)
//	[fp-104 .. fp-100) : pad (4B)
//	[fp-108 .. fp-104) : saved_delay_ns (4B)
//	[fp-112 .. fp-108) : saved_skb_len (4B)
//	[fp-116 .. fp-112) : budget_epoch_key (4B: u32 floor(now_ns / 1e9))
//	[fp-120 .. fp-116) : pad (4B)
//	[fp-128 .. fp-120) : zero_u64 (8B: initial value 0 for BPF_NOEXIST epoch insert)
func buildFirstPacketProgram(fds firstPacketMapFDs) ([]bpfInsn, error) {
	a := newBPFAsm()

	// r6 = struct __sk_buff *ctx
	a.emit(bpfALU64|bpfMOV|bpfX, regR6, regR1, 0, 0)

	// 1. Anti-loop guard: never re-clone an already-duplicated skb.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR6, skbOffMark, 0)
	a.emit(bpfALU|bpfAND|bpfK, regR1, 0, 0, firstPktDupMarkBit)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 0, "pass")

	// Pre-zero shared lookup key [fp-48] = 0 for config/budget/stats array maps.
	a.emit(bpfALU|bpfMOV|bpfK, regR0, 0, 0, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR0, -48, 0)

	// 2. Dispatch IPv4 vs IPv6 by skb->protocol.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR6, skbOffProtocol, 0)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR1, 0, ethPIPv4BE, "ipv4")
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR1, 0, ethPIPv6BE, "ipv6")
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "pass")

	// --- IPv4 path (fixed 14B Ethernet + 20B IPv4 + 20B TCP = 54B) ---
	a.label("ipv4")
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR6, skbOffData, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regR6, skbOffDataEnd, 0)
	a.emit(bpfALU64|bpfMOV|bpfX, regR4, regR2, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR4, 0, 0, 54)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR4, regR3, 0, "stat_parse_skip")

	// Require untagged IPv4 Ethernet frame, standard 20B IPv4 header (0x45), TCP (6), non-fragment.
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 12, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, ethPIPv4BE, "stat_parse_skip")
	a.emit(bpfLDX|bpfB|bpfMEM, regR1, regR2, 14, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 0x45, "stat_parse_skip")
	a.emit(bpfLDX|bpfB|bpfMEM, regR1, regR2, 23, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 6, "pass")
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 20, 0) // ip->frag_off
	a.emit(bpfALU|bpfEND|bpfTOBE, regR1, 0, 0, 16)
	a.emit(bpfALU|bpfAND|bpfK, regR1, 0, 0, 0x3fff) // MF | frag_offset
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 0, "stat_parse_skip")

	// Validate TCP data offset >= 20B and compute payload_len = ip_tot_len - 20 - tcp_hdr_len >= 0.
	a.emit(bpfLDX|bpfB|bpfMEM, regR1, regR2, 46, 0)
	a.emit(bpfALU64|bpfRSH|bpfK, regR1, 0, 0, 4)
	a.emit(bpfALU64|bpfLSH|bpfK, regR1, 0, 0, 2)
	a.jmp(bpfJMP|bpfJLT|bpfK, regR1, 0, 20, "stat_parse_skip")
	a.emit(bpfLDX|bpfH|bpfMEM, regR9, regR2, 16, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR9, 0, 0, 16)
	a.emit(bpfALU64|bpfSUB|bpfK, regR9, 0, 0, 20)
	a.emit(bpfALU64|bpfSUB|bpfX, regR9, regR1, 0, 0)
	a.jmp(bpfJMP|bpfJSLT|bpfK, regR9, 0, 0, "stat_parse_skip")

	// Zero-init 40-byte flow_key [fp-40 .. fp-0).
	a.emit(bpfALU64|bpfMOV|bpfK, regR0, 0, 0, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -40, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -32, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -24, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -16, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -8, 0)

	// src_ip (data+26), dst_ip (data+30), sport (data+34), dport (data+36), family=4.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR2, 26, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -40, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR2, 30, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -24, 0)
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 34, 0)
	a.emit(bpfSTX|bpfH|bpfMEM, regFP, regR1, -8, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR1, 0, 0, 16)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -44, 0) // ports_key
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 36, 0)
	a.emit(bpfSTX|bpfH|bpfMEM, regFP, regR1, -6, 0)
	a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, 4)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -4, 0)

	// r8 = host-order tcp->seq, r7 = tcp->flags.
	a.emit(bpfLDX|bpfW|bpfMEM, regR8, regR2, 38, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR8, 0, 0, 32)
	a.emit(bpfLDX|bpfB|bpfMEM, regR7, regR2, 47, 0)
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "check_port")

	// --- IPv6 path (fixed 14B Ethernet + 40B IPv6 + 20B TCP = 74B) ---
	a.label("ipv6")
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR6, skbOffData, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regR6, skbOffDataEnd, 0)
	a.emit(bpfALU64|bpfMOV|bpfX, regR4, regR2, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR4, 0, 0, 74)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR4, regR3, 0, "stat_parse_skip")

	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 12, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, ethPIPv6BE, "stat_parse_skip")
	a.emit(bpfLDX|bpfB|bpfMEM, regR1, regR2, 20, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 6, "pass")

	// Validate TCP data offset >= 20B and payload_len = ip6_payload_len - tcp_hdr_len >= 0.
	a.emit(bpfLDX|bpfB|bpfMEM, regR1, regR2, 66, 0)
	a.emit(bpfALU64|bpfRSH|bpfK, regR1, 0, 0, 4)
	a.emit(bpfALU64|bpfLSH|bpfK, regR1, 0, 0, 2)
	a.jmp(bpfJMP|bpfJLT|bpfK, regR1, 0, 20, "stat_parse_skip")
	a.emit(bpfLDX|bpfH|bpfMEM, regR9, regR2, 18, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR9, 0, 0, 16)
	a.emit(bpfALU64|bpfSUB|bpfX, regR9, regR1, 0, 0)
	a.jmp(bpfJMP|bpfJSLT|bpfK, regR9, 0, 0, "stat_parse_skip")

	// Fill 40-byte flow_key: src_ip (data+22..38), dst_ip (data+38..54), sport (54), dport (56), family=6.
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regR2, 22, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -40, 0)
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regR2, 30, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -32, 0)
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regR2, 38, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -24, 0)
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regR2, 46, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -16, 0)
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 54, 0)
	a.emit(bpfSTX|bpfH|bpfMEM, regFP, regR1, -8, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR1, 0, 0, 16)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -44, 0)
	a.emit(bpfLDX|bpfH|bpfMEM, regR1, regR2, 56, 0)
	a.emit(bpfSTX|bpfH|bpfMEM, regFP, regR1, -6, 0)
	a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, 6)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -4, 0)

	// r8 = host-order tcp->seq, r7 = tcp->flags.
	a.emit(bpfLDX|bpfW|bpfMEM, regR8, regR2, 58, 0)
	a.emit(bpfALU|bpfEND|bpfTOBE, regR8, 0, 0, 32)
	a.emit(bpfLDX|bpfB|bpfMEM, regR7, regR2, 67, 0)

	// --- Common: filter strictly to registered Brutal TCP source ports ---
	a.label("check_port")
	a.ldMapFD(regR1, fds.Ports)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -44)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")

	// Clean up flow state on FIN (0x01) or RST (0x04) regardless of skb->len.
	a.emit(bpfALU64|bpfMOV|bpfX, regR1, regR7, 0, 0)
	a.emit(bpfALU64|bpfAND|bpfK, regR1, 0, 0, 0x05)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 0, "del_flow")

	// Skip large bulk/GSO packets on target ports and record len_skipped counter.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR6, skbOffLen, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -112, 0) // saved_skb_len
	a.jmp(bpfJMP|bpfJGT|bpfK, regR1, 0, firstPktMaxSkbLen, "stat_len_skip")

	// Capture monotonic timestamp once for TTL + budget + EDT delay.
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncKtimeGetNs)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR0, -64, 0) // saved_now_ns

	// Handshake SYN-ACK (0x12) vs normal data packet.
	a.emit(bpfALU64|bpfMOV|bpfX, regR1, regR7, 0, 0)
	a.emit(bpfALU64|bpfAND|bpfK, regR1, 0, 0, 0x12)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR1, 0, 0x12, "syn_ack")

	// --- Data packet path: require payload_len > 0 ---
	a.jmp(bpfJMP|bpfJSLE|bpfK, regR9, 0, 0, "pass")

	// Lookup active flow; keep flow_ptr in callee-saved r7 (tcp_flags no longer needed).
	a.ldMapFD(regR1, fds.Flows)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -40)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")
	a.emit(bpfALU64|bpfMOV|bpfX, regR7, regR0, 0, 0) // r7 = flow_ptr

	// Lookup config_map[0] into r0.
	a.ldMapFD(regR1, fds.Config)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -48)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")

	// Data copies enabled & max_window_bytes > 0?
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR0, 12, 0) // data_enabled
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR1, 0, 0, "pass")
	a.emit(bpfLDX|bpfW|bpfMEM, regR4, regR0, 0, 0) // r4 = max_window_bytes
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR4, 0, 0, "pass")

	// Check flow TTL (prevents 4 GiB sequence wraparound on long-lived connections from re-triggering).
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regFP, -64, 0) // now_ns
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regR7, 16, 0)  // created_ns
	a.emit(bpfALU64|bpfSUB|bpfX, regR1, regR2, 0, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regR0, 28, 0) // flow_ttl_ms
	a.emit(bpfALU64|bpfMUL|bpfK, regR3, 0, 0, 1_000_000)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR1, regR3, 0, "del_flow")

	// Check per-flow dup_pkts < max_dup_pkts.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 4, 0) // dup_pkts
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR0, 4, 0) // max_dup_pkts
	a.jmp(bpfJMP|bpfJGE|bpfX, regR1, regR2, 0, "pass")

	// M01: First post-SYN-ACK data byte starts at ISS+1, so compute rel_start = (u32)(seq - (iss + 1))
	// and require strict non-overlap (rel_start >= max_seq_end) AND full segment rel_end <= max_window_bytes!
	// This allows exact 4 x 4096B = 16,384B window while blocking both exact retransmits and 1-byte sliding overlap.
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 0, 0) // iss
	a.emit(bpfALU|bpfMOV|bpfX, regR3, regR8, 0, 0) // 32-bit zero-extended seq
	a.emit(bpfALU|bpfSUB|bpfX, regR3, regR1, 0, 0) // 32-bit modular (seq - iss)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR3, 0, 0, "pass") // seq == iss cannot carry post-SYN payload
	a.emit(bpfALU|bpfSUB|bpfK, regR3, 0, 0, 1)     // 32-bit zero-extended rel_start = seq - (iss + 1)
	a.jmp(bpfJMP|bpfJGE|bpfX, regR3, regR4, 0, "pass")

	// --- 同流只允许一个数据段在途，不自旋。先取得名额，再读上一段已提交的序号 ---
	// 使用现有 XADD 指令。重入时放行原包，所有成功和失败出口都归还名额。
	const inflightOffset = 24
	emitDataSlot := func(delta int32) {
		a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, delta)
		a.emit(bpfSTX|bpfW|bpfXADD, regR7, regR1, inflightOffset, 0)
	}
	emitDataSlot(1)
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, inflightOffset, 0)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR1, 0, 1, "release_data")
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR7, 12, 0)
	a.jmp(bpfJMP|bpfJLT|bpfX, regR3, regR2, 0, "release_data")
	a.emit(bpfALU64|bpfADD|bpfX, regR3, regR9, 0, 0)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR3, regR4, 0, "release_data")

	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR3, -96, 0)  // saved_seq_end
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR9, -100, 0) // saved_payload_len
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR0, 8, 0)    // delay_ns
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -108, 0) // saved_delay_ns

	// --- 预留单流包数，载荷和序号只在成功后提交 ---
	a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, 1)
	a.emit(bpfSTX|bpfW|bpfXADD, regR7, regR1, 4, 0) // flow.dup_pkts += 1
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 4, 0)  // re-read post-XADD dup_pkts
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR0, 4, 0)  // max_dup_pkts
	a.jmp(bpfJMP|bpfJGT|bpfX, regR1, regR2, 0, "refund_flow_pass")

	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "check_budget")

	// --- Delete flow on FIN/RST or TTL expiry ---
	a.label("del_flow")
	a.ldMapFD(regR1, fds.Flows)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -40)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapDeleteElem)
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "pass")

	// --- Handshake SYN-ACK path (same ISS retries are capped and NEVER reset flow budget!) ---
	a.label("syn_ack")
	// F11: Duplicate ONLY 0-payload handshakes here; any payload-bearing SYN-ACK skips
	// duplication cleanly so seq high-water tracking and window budgets stay strictly unified.
	a.jmp(bpfJMP|bpfJNE|bpfK, regR9, 0, 0, "pass")

	a.ldMapFD(regR1, fds.Flows)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -40)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.emit(bpfALU64|bpfMOV|bpfX, regR7, regR0, 0, 0) // r7 = existing flow_ptr (may be NULL)

	a.ldMapFD(regR1, fds.Config)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -48)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")

	a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -96, 0)  // saved_seq_end = 0
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -100, 0) // saved_payload_len = 0 (pure SYN-ACK)
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR0, 8, 0)    // delay_ns
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -108, 0)

	// If flow exists with SAME ISS and within TTL, cap SYN-ACK retries to max_synack_dups without resetting!
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR7, 0, 0, "syn_ack_new")
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 0, 0) // existing iss
	a.jmp(bpfJMP|bpfJNE|bpfX, regR1, regR8, 0, "syn_ack_new")
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regFP, -64, 0) // now_ns
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regR7, 16, 0)  // created_ns
	a.emit(bpfALU64|bpfSUB|bpfX, regR1, regR2, 0, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regR0, 28, 0) // flow_ttl_ms
	a.emit(bpfALU64|bpfMUL|bpfK, regR3, 0, 0, 1_000_000)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR1, regR3, 0, "syn_ack_new")

	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 4, 0)  // existing dup_pkts
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR0, 24, 0) // max_synack_dups
	a.jmp(bpfJMP|bpfJGE|bpfX, regR1, regR2, 0, "pass")
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "syn_ack_reserve")

	a.label("syn_ack_new")
	// --- fp-64 已是当前时间，与 created_ns 的位置相同 ---
	a.emit(bpfALU64|bpfMOV|bpfK, regR1, 0, 0, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -80, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -72, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -56, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR8, -80, 0)

	a.ldMapFD(regR1, fds.Flows)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -40)
	a.emit(bpfALU64|bpfMOV|bpfX, regR3, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR3, 0, 0, -80)
	a.emit(bpfALU64|bpfMOV|bpfK, regR4, 0, 0, 0) // BPF_ANY
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapUpdateElem)

	// Re-lookup flow_ptr into r7 and config_ptr into r0.
	a.ldMapFD(regR1, fds.Flows)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -40)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")
	a.emit(bpfALU64|bpfMOV|bpfX, regR7, regR0, 0, 0)

	a.ldMapFD(regR1, fds.Config)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -48)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")

	// R10: Atomically pre-reserve 1 packet slot for SYN-ACK (saved_payload_len=0).
	a.label("syn_ack_reserve")
	a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, 1)
	a.emit(bpfSTX|bpfW|bpfXADD, regR7, regR1, 4, 0) // flow.dup_pkts += 1
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR7, 4, 0)  // post-XADD dup_pkts
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR0, 24, 0) // max_synack_dups
	a.jmp(bpfJMP|bpfJGT|bpfX, regR1, regR2, 0, "refund_flow_pass")

	// --- Node-level egress byte budget check (K04/F07: per-second epoch LRU hash + BPF_NOEXIST!) ---
	// Each monotonic second (epoch = now_ns / 1e9) has its own isolated entry created atomically via
	// BPF_NOEXIST and mutated strictly via BPF_XADD. This eliminates both concurrent double-zeroing
	// on second rollover AND cross-second clone-error refunds corrupting the new second's budget.
	a.label("check_budget")
	// Entry invariant: r0 = config_ptr (non-null), r7 = flow_ptr (non-null, dup_pkts reserved).
	a.emit(bpfLDX|bpfDW|bpfMEM, regR9, regR0, 16, 0) // r9 = budget_bytes_per_sec
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR9, 0, 0, "refund_flow_budget_skip")

	// Compute 1-second monotonic epoch key [fp-116] = (u32)(now_ns / 1_000_000_000).
	a.emit(bpfLDX|bpfDW|bpfMEM, regR1, regFP, -64, 0) // now_ns
	a.emit(bpfALU64|bpfDIV|bpfK, regR1, 0, 0, 1_000_000_000)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -116, 0) // budget_epoch_key

	a.ldMapFD(regR1, fds.Budget)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -116)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJNE|bpfK, regR0, 0, 0, "budget_slot_ready")

	// Atomic create-if-absent (BPF_NOEXIST): concurrent CPUs racing on the first packet of a new
	// second get -EEXIST and share the single zero-initialized entry without ever overwriting used_bytes.
	a.emit(bpfALU64|bpfMOV|bpfK, regR1, 0, 0, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR1, -128, 0) // zero_u64 = 0
	a.ldMapFD(regR1, fds.Budget)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -116)
	a.emit(bpfALU64|bpfMOV|bpfX, regR3, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR3, 0, 0, -128)
	a.emit(bpfALU64|bpfMOV|bpfK, regR4, 0, 0, bpfNoExist)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapUpdateElem)

	a.ldMapFD(regR1, fds.Budget)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -116)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "refund_flow_pass")

	a.label("budget_slot_ready")
	a.emit(bpfALU64|bpfMOV|bpfX, regR8, regR0, 0, 0) // r8 = &budget[epoch].used_bytes

	// Fast-reject before touching cacheline, then atomically PRE-RESERVE budget via BPF_XADD
	// BEFORE calling bpf_clone_redirect, and refund ONLY this epoch's slot on overshoot or clone error.
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regR8, 0, 0)   // used_bytes
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regFP, -112, 0) // skb_len
	a.emit(bpfALU64|bpfADD|bpfX, regR2, regR3, 0, 0)
	a.jmp(bpfJMP|bpfJGT|bpfX, regR2, regR9, 0, "refund_flow_budget_skip")

	// Atomic pre-reservation before clone.
	a.emit(bpfSTX|bpfDW|bpfXADD, regR8, regR3, 0, 0) // budget[epoch].used_bytes += skb_len
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regR8, 0, 0)  // re-read post-XADD used_bytes
	a.jmp(bpfJMP|bpfJLE|bpfX, regR2, regR9, 0, "budget_reserved")

	// Overshot concurrently: refund reservation to THIS epoch slot (never underflows since slot is never zeroed) and skip.
	a.emit(bpfALU64|bpfMOV|bpfK, regR4, 0, 0, 0)
	a.emit(bpfALU64|bpfSUB|bpfX, regR4, regR3, 0, 0) // r4 = -skb_len
	a.emit(bpfSTX|bpfDW|bpfXADD, regR8, regR4, 0, 0) // budget[epoch].used_bytes -= skb_len
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "refund_flow_budget_skip")

	// --- Clone & schedule duplicate with target EDT offset (+delay_ns) ---
	// Entry invariant: r6 = ctx, r7 = flow_ptr, r8 = budget_ptr (with skb_len already reserved).
	a.label("budget_reserved")
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regR6, skbOffMark, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regFP, regR1, -92, 0) // saved_orig_mark
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regR6, skbOffTstamp, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regFP, regR2, -88, 0) // saved_orig_tstamp

	// target_tstamp = max(orig_tstamp, now_ns) + delay_ns
	a.emit(bpfLDX|bpfDW|bpfMEM, regR3, regFP, -64, 0) // now_ns
	a.emit(bpfALU64|bpfMOV|bpfX, regR9, regR2, 0, 0)
	a.jmp(bpfJMP|bpfJGE|bpfX, regR9, regR3, 0, "add_delay")
	a.emit(bpfALU64|bpfMOV|bpfX, regR9, regR3, 0, 0)

	a.label("add_delay")
	a.emit(bpfLDX|bpfW|bpfMEM, regR4, regFP, -108, 0) // delay_ns
	a.emit(bpfALU64|bpfADD|bpfX, regR9, regR4, 0, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regR6, regR9, skbOffTstamp, 0)

	a.emit(bpfALU|bpfOR|bpfK, regR1, 0, 0, firstPktDupMarkBit)
	a.emit(bpfSTX|bpfW|bpfMEM, regR6, regR1, skbOffMark, 0)

	a.emit(bpfALU64|bpfMOV|bpfX, regR1, regR6, 0, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR2, regR6, skbOffIfindex, 0)
	a.emit(bpfALU64|bpfMOV|bpfK, regR3, 0, 0, 0) // egress
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncCloneRedirect)

	// Always restore original skb metadata before any branch.
	a.emit(bpfLDX|bpfDW|bpfMEM, regR2, regFP, -88, 0)
	a.emit(bpfSTX|bpfDW|bpfMEM, regR6, regR2, skbOffTstamp, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regFP, -92, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regR6, regR1, skbOffMark, 0)

	// Only keep per-flow & node reservations when bpf_clone_redirect succeeded (r0 == 0)!
	a.jmp(bpfJMP|bpfJNE|bpfK, regR0, 0, 0, "refund_clone_err")

	// --- 握手没有载荷。数据副本成功才提交水位，失败可重试同一段 ---
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regFP, -100, 0)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR1, 0, 0, "commit_stats")
	a.emit(bpfSTX|bpfW|bpfXADD, regR7, regR1, 8, 0)
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regFP, -96, 0)
	a.emit(bpfSTX|bpfW|bpfMEM, regR7, regR3, 12, 0)
	emitDataSlot(-1)

	a.label("commit_stats")
	// Budget & per-flow counters were pre-reserved via BPF_XADD before clone; now update global stats.
	a.ldMapFD(regR1, fds.Stats)
	a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
	a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -48)
	a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
	a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")
	a.emit(bpfALU64|bpfMOV|bpfK, regR1, 0, 0, 1)
	a.emit(bpfSTX|bpfDW|bpfXADD, regR0, regR1, 0, 0) // cloned_pkts++
	a.emit(bpfLDX|bpfW|bpfMEM, regR1, regFP, -112, 0)
	a.emit(bpfSTX|bpfDW|bpfXADD, regR0, regR1, 8, 0) // cloned_bytes += skb_len
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "pass")

	// --- 失败路径退还单流包数和数据名额，握手从未占用数据名额 ---
	emitFlowRefund := func(done string) {
		a.emit(bpfALU|bpfMOV|bpfK, regR1, 0, 0, -1)
		a.emit(bpfSTX|bpfW|bpfXADD, regR7, regR1, 4, 0)
		a.emit(bpfLDX|bpfW|bpfMEM, regR2, regFP, -100, 0)
		a.jmp(bpfJMP|bpfJEQ|bpfK, regR2, 0, 0, done)
		emitDataSlot(-1)
	}

	a.label("refund_clone_err")
	a.emit(bpfLDX|bpfW|bpfMEM, regR3, regFP, -112, 0) // skb_len
	a.emit(bpfALU64|bpfMOV|bpfK, regR4, 0, 0, 0)
	a.emit(bpfALU64|bpfSUB|bpfX, regR4, regR3, 0, 0) // r4 = -skb_len
	a.emit(bpfSTX|bpfDW|bpfXADD, regR8, regR4, 0, 0) // budget[orig_epoch].used_bytes -= skb_len
	emitFlowRefund("stat_clone_err")

	// --- Diagnostic counter increments ---
	emitStatInc := func(lbl string, fieldOff int16) {
		a.label(lbl)
		a.ldMapFD(regR1, fds.Stats)
		a.emit(bpfALU64|bpfMOV|bpfX, regR2, regFP, 0, 0)
		a.emit(bpfALU64|bpfADD|bpfK, regR2, 0, 0, -48)
		a.emit(bpfJMP|bpfCALL, 0, 0, 0, bpfFuncMapLookupElem)
		a.jmp(bpfJMP|bpfJEQ|bpfK, regR0, 0, 0, "pass")
		a.emit(bpfALU64|bpfMOV|bpfK, regR1, 0, 0, 1)
		a.emit(bpfSTX|bpfDW|bpfXADD, regR0, regR1, fieldOff, 0)
		a.jmp(bpfJMP|bpfJA, 0, 0, 0, "pass")
	}
	emitStatInc("stat_clone_err", 16)
	a.label("refund_flow_budget_skip")
	emitFlowRefund("stat_budget_skip")
	emitStatInc("stat_budget_skip", 24)
	emitStatInc("stat_len_skip", 32)
	emitStatInc("stat_parse_skip", 40)
	a.label("refund_flow_pass")
	emitFlowRefund("pass")
	a.jmp(bpfJMP|bpfJA, 0, 0, 0, "pass")
	a.label("release_data")
	emitDataSlot(-1)

	// --- Unified exit: TC_ACT_UNSPEC (-1) lets downstream TC filters continue normally ---
	a.label("pass")
	a.emit(bpfALU64|bpfMOV|bpfK, regR0, 0, 0, tcActUnspec)
	a.emit(bpfJMP|bpfEXIT, 0, 0, 0, 0)

	return a.finalize()
}
