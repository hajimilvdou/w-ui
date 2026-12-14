package client

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"w-ui/pkg/protocol"
)

// --- 索引保存位置和摘要，按需缓存一个未满窗口的只读明细。磁盘仍为旧版 JSON 数组 ---
type trafficIndex struct {
	info    os.FileInfo
	records []trafficRecord
	preview [][]protocol.UserTrafficDelta
}

const (
	trafficAckFileName = pendingTrafficFileName + ".ack"
	trafficAckMinSize  = 64 << 10 // 小队列沿用单文件，避免额外的文件操作
	trafficAckSize     = 4 + sha256.Size
)

// --- 前四字节记录已确认的连续批次数，摘要绑定该数量及主文件的全部批次和顺序 ---
func (q trafficIndex) checkpoint(count int) []byte {
	data := binary.BigEndian.AppendUint32(make([]byte, 0, trafficAckSize), uint32(count))
	h := sha256.New()
	h.Write(data)
	for i := range q.records {
		h.Write(q.records[i].digest[:])
	}
	return h.Sum(data)
}

func (q trafficIndex) useCheckpoint() bool {
	return len(q.records) > 1 && q.info.Size() >= trafficAckMinSize
}

// --- 进度文件独立替换，主文件的缓存命中时也要核对。旧进度绝不能跳过新批次 ---
func (q trafficIndex) remaining(dir string) ([]trafficRecord, error) {
	if !q.useCheckpoint() {
		return q.records, nil
	}
	f, err := os.Open(filepath.Join(dir, trafficAckFileName))
	if errors.Is(err, os.ErrNotExist) {
		return q.records, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, trafficAckSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) == trafficAckSize {
		count := int(binary.BigEndian.Uint32(data))
		if count > 0 && count < len(q.records) && bytes.Equal(data, q.checkpoint(count)) {
			return q.records[count:], nil
		}
	}
	// --- 主文件替换后清理前中断，或进度损坏。交由主控按启动标识和序号去重 ---
	return q.records, nil
}

// --- 只确认队首；末批、乱序确认、补入重试批次均由原子重写完成 ---
func (s *SnapshotStore) checkpointHeadLocked(queue []trafficRecord) ([]trafficRecord, error) {
	if _, err := s.rawTrafficLocked(queue[0]); err != nil {
		return nil, err
	}
	count := len(s.queue.records) - len(queue) + 1
	if err := atomicWriteFile(filepath.Join(s.dataDir, trafficAckFileName), s.queue.checkpoint(count)); err != nil {
		return nil, err
	}
	return queue[1:], nil
}

// --- 主控按节点和启动标识记录最高序号。旧队列缺少启动标识时只校验批次编号 ---
type trafficStream struct {
	nodeID uint
	bootID string
}

func streamOf(batch *protocol.TrafficReportPayload) trafficStream {
	return trafficStream{nodeID: batch.NodeID, bootID: batch.XrayBootID}
}

func (stream trafficStream) checkSequence(seq, previous int64) error {
	if stream.bootID != "" && seq <= previous {
		return errors.New("同次启动的计费批次序号未递增")
	}
	return nil
}

// --- 索引已按启动标识校验过顺序，追加时只需回查最近一批 ---
func checkTrafficTail(queue []trafficRecord, batch *protocol.TrafficReportPayload) error {
	stream := streamOf(batch)
	for i := len(queue) - 1; i >= 0; i-- {
		if queue[i].stream == stream {
			return stream.checkSequence(batch.Seq, queue[i].seq)
		}
	}
	return nil
}

type trafficRecord struct {
	id         string
	stream     trafficStream
	seq        int64
	offset     int64
	size       int
	digest     [sha256.Size]byte
	canonical  bool
	replayable bool
}

func newTrafficRecord(batch *protocol.TrafficReportPayload, offset int64, data []byte) trafficRecord {
	return trafficRecord{
		id: batch.BatchID, stream: streamOf(batch), seq: batch.Seq,
		offset: offset, size: len(data), digest: sha256.Sum256(data),
		canonical: true, replayable: hasReplayIdentity(batch),
	}
}

// --- 入队前只编码一次，按实际字节数选择写入方式 ---
type encodedTraffic struct {
	record trafficRecord
	data   []byte
}

func encodeTraffic(batch *protocol.TrafficReportPayload) (encodedTraffic, error) {
	if batch == nil {
		return encodedTraffic{}, nil
	}
	data, err := json.Marshal(batch)
	if err != nil {
		return encodedTraffic{}, err
	}
	return encodedTraffic{record: newTrafficRecord(batch, 0, data), data: data}, nil
}

func sameTrafficFile(old, current os.FileInfo) bool {
	return old != nil && old.Size() == current.Size() && old.ModTime().Equal(current.ModTime()) && os.SameFile(old, current)
}

func (s *SnapshotStore) trafficIndexLocked() ([]trafficRecord, error) {
	path := filepath.Join(s.dataDir, pendingTrafficFileName)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		s.queue = trafficIndex{}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sameTrafficFile(s.queue.info, info) {
		return s.queue.remaining(s.dataDir)
	}
	s.queue = trafficIndex{}
	records, err := s.scanTrafficQueue(path)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		if err := s.recoverTruncatedQueueLocked(path, info, records); err != nil {
			return nil, err
		}
		return s.queue.remaining(s.dataDir)
	}
	if err != nil {
		return nil, fmt.Errorf("读取计费队列: %w", err)
	}
	s.queue = trafficIndex{info: info, records: records}
	return s.queue.remaining(s.dataDir)
}

// --- 按内容命名原件备份。分块复制并复核摘要，不把整个离线队列载入内存 ---
func backupTruncatedQueue(path string, info os.FileInfo) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	h := sha256.New()
	if _, err := io.Copy(h, src); err != nil {
		return "", err
	}
	digest := h.Sum(nil)
	backup := fmt.Sprintf("%s.corrupt-%x", path, digest)
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h.Reset()
	err = atomicWrite(backup, func(dst *os.File) error {
		if _, err := io.Copy(io.MultiWriter(dst, h), src); err != nil {
			return err
		}
		current, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !sameTrafficFile(info, current) || !bytes.Equal(digest, h.Sum(nil)) {
			return errors.New("截断队列已变化，停止恢复")
		}
		return nil
	})
	return backup, err
}

// --- 仅恢复扫描时已完整校验的记录。原样复制各批次，保留旧字段和确认进度摘要 ---
func (s *SnapshotStore) recoverTruncatedQueueLocked(path string, info os.FileInfo, records []trafficRecord) error {
	for _, r := range records {
		if !r.replayable {
			return errors.New("计费批次标识不完整，已保留原文件")
		}
	}
	backup, err := backupTruncatedQueue(path, info)
	if err != nil {
		return fmt.Errorf("备份截断的计费队列: %w", err)
	}
	// --- 扫描和备份的文件均已关闭，Windows 可原子替换。重写时再次核对每批摘要 ---
	if _, err := s.rewriteTrafficLocked(records, -1, encodedTraffic{}); err != nil {
		return fmt.Errorf("写回恢复的计费队列: %w", err)
	}
	if s.queue.info == nil {
		return errors.New("恢复后无法读取计费队列信息")
	}
	log.Printf("[agent] 计费队列被截断，已恢复 %d 个完整批次，原件备份为 %s", len(records), filepath.Base(backup))
	return nil
}

// --- 冷启动先校验整条队列，每次只解析一批，避免跳过损坏项推进计费水位 ---
func (s *SnapshotStore) scanTrafficQueue(path string) ([]trafficRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, errors.New("计费队列必须是 JSON 数组")
	}
	records := make([]trafficRecord, 0)
	ids := make(map[string]struct{})
	lastSeq := make(map[trafficStream]int64)
	var raw json.RawMessage
	for dec.More() {
		if err := dec.Decode(&raw); err != nil {
			return records, err
		}
		var batch protocol.TrafficReportPayload
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, fmt.Errorf("计费队列格式不兼容: %w", err)
		}
		if err := s.checkNode(batch.NodeID); err != nil {
			return nil, err
		}
		if !hasBatchIdentity(&batch) {
			return nil, fmt.Errorf("计费队列第 %d 项缺少标识或序号", len(records)+1)
		}
		if _, exists := ids[batch.BatchID]; exists {
			return nil, fmt.Errorf("计费队列第 %d 项批次标识重复", len(records)+1)
		}
		stream := streamOf(&batch)
		if err := stream.checkSequence(batch.Seq, lastSeq[stream]); err != nil {
			return nil, fmt.Errorf("计费队列第 %d 项: %w", len(records)+1, err)
		}
		ids[batch.BatchID] = struct{}{}
		lastSeq[stream] = batch.Seq
		canonical, err := json.Marshal(batch)
		if err != nil {
			return nil, err
		}
		r := newTrafficRecord(&batch, dec.InputOffset()-int64(len(raw)), raw)
		r.canonical = bytes.Equal(raw, canonical)
		records = append(records, r)
	}
	end, err := dec.Token()
	if err != nil {
		return records, err
	}
	if end != json.Delim(']') {
		return nil, errors.New("计费队列缺少结束标记")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("计费队列包含多余数据")
	}
	return records, nil
}

func (r trafficRecord) read(f *os.File, buf []byte) ([]byte, error) {
	if cap(buf) < r.size {
		buf = make([]byte, r.size)
	}
	buf = buf[:r.size]
	if _, err := f.ReadAt(buf, r.offset); err != nil {
		return nil, err
	}
	if sha256.Sum256(buf) != r.digest {
		return nil, errors.New("计费批次内容已变化，已中止读取")
	}
	return buf, nil
}

func (s *SnapshotStore) rawTrafficLocked(r trafficRecord) ([]byte, error) {
	f, err := os.Open(filepath.Join(s.dataDir, pendingTrafficFileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return r.read(f, nil)
}

func (s *SnapshotStore) decodeTrafficLocked(r trafficRecord, batch *protocol.TrafficReportPayload) error {
	data, err := s.rawTrafficLocked(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, batch)
}

// --- 仅在重放窗口有余量时预估追加批次。缓存属于当前索引，重写后随索引一起失效 ---
func (s *SnapshotStore) pendingQuotaDeltas() ([][]protocol.UserTrafficDelta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := &s.queue
	if q.info == nil || len(q.records) == 0 {
		return nil, nil
	}
	queue, err := q.remaining(s.dataDir)
	if err != nil {
		return nil, err
	}
	if _, room := replayPrefix(queue); !room {
		return nil, nil
	}
	// --- 同一索引只会确认连续前缀，剩余长度唯一确定未确认的后缀 ---
	if len(q.preview) == len(queue) {
		return q.preview, nil
	}
	f, err := os.Open(filepath.Join(s.dataDir, pendingTrafficFileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	preview := make([][]protocol.UserTrafficDelta, len(queue))
	var buf []byte
	for i, record := range queue {
		buf, err = record.read(f, buf)
		if err != nil {
			return nil, err
		}
		var batch protocol.TrafficReportPayload
		if err := json.Unmarshal(buf, &batch); err != nil {
			return nil, err
		}
		preview[i] = batch.UserDeltas
	}
	q.preview = preview
	return preview, nil
}

func (s *SnapshotStore) replayIndex() ([]trafficRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue, err := s.pendingIndexLocked()
	if err == nil && len(queue) >= maxPendingBatches {
		// --- 满队列暂不能合并重试批次，也要在发送队首前确认顺序 ---
		_, err = s.readDeferredTraffic(filepath.Join(s.dataDir, deferredTrafficFileName), s.queue.records)
	}
	return queue, err
}

// --- 发送不持锁。前一批发送期间可能收到回执，必须按新位置读取 ---
func (s *SnapshotStore) replayPayload(original trafficRecord) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue, err := s.trafficIndexLocked()
	if err != nil {
		return nil, err
	}
	i := trafficBatchIndex(queue, original.id)
	if i < 0 {
		return nil, nil
	}
	r := queue[i]
	if original.digest != r.digest {
		return nil, errors.New("重放期间同一计费批次的数据发生变化")
	}
	if r.canonical {
		return s.rawTrafficLocked(r)
	}
	// --- 旧格式按协议重新编码，避免把本地额外字段发给主控 ---
	var batch protocol.TrafficReportPayload
	if err := s.decodeTrafficLocked(r, &batch); err != nil {
		return nil, err
	}
	return json.Marshal(batch)
}

// --- 未变更的批次复用同一块缓冲区逐条复制。只有原子替换成功后才发布新索引 ---
func (s *SnapshotStore) rewriteTrafficLocked(queue []trafficRecord, drop int, add encodedTraffic) ([]trafficRecord, error) {
	path := filepath.Join(s.dataDir, pendingTrafficFileName)
	next := make([]trafficRecord, 0, len(queue)+1)
	err := atomicWrite(path, func(dst *os.File) error {
		w := bufio.NewWriter(dst)
		if err := w.WriteByte('['); err != nil {
			return err
		}
		offset := int64(1)
		appendRecord := func(r trafficRecord, raw []byte) error {
			if len(next) > 0 {
				if err := w.WriteByte(','); err != nil {
					return err
				}
				offset++
			}
			r.offset = offset
			if _, err := w.Write(raw); err != nil {
				return err
			}
			offset += int64(len(raw))
			next = append(next, r)
			return nil
		}
		if len(queue) > 0 {
			src, err := os.Open(path)
			if err != nil {
				return err
			}
			defer src.Close()
			var buf []byte
			for i, r := range queue {
				buf, err = r.read(src, buf)
				if err != nil {
					return err
				}
				if i == drop {
					continue
				}
				if err := appendRecord(r, buf); err != nil {
					return err
				}
			}
		}
		if add.data != nil {
			if err := appendRecord(add.record, add.data); err != nil {
				return err
			}
		}
		if err := w.WriteByte(']'); err != nil {
			return err
		}
		return w.Flush()
	})
	if err != nil {
		return nil, err
	}
	// --- 主文件已经提交，清理失败也不能要求调用方重复入队 ---
	if s.queue.useCheckpoint() {
		if err := os.Remove(filepath.Join(s.dataDir, trafficAckFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("[agent] 清理已合并的计费确认进度失败: %v", err)
		}
	}
	// --- 写入已经成功。取不到元数据时，下次访问重新扫描 ---
	info, _ := os.Stat(path)
	s.queue = trafficIndex{info: info, records: next}
	return next, nil
}
