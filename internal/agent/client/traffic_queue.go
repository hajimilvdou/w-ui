package client

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"w-ui/pkg/protocol"
)

// --- 索引只在内存中保存位置和摘要。磁盘仍是旧版可读的 JSON 数组 ---
type trafficIndex struct {
	info    os.FileInfo
	records []trafficRecord
}

type trafficRecord struct {
	id        string
	offset    int64
	size      int
	digest    [sha256.Size]byte
	canonical bool
}

func newTrafficRecord(id string, offset int64, data []byte) trafficRecord {
	return trafficRecord{id: id, offset: offset, size: len(data), digest: sha256.Sum256(data), canonical: true}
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
	if old := s.queue.info; old != nil && old.Size() == info.Size() && old.ModTime().Equal(info.ModTime()) && os.SameFile(old, info) {
		return s.queue.records, nil
	}
	s.queue = trafficIndex{}
	records, err := scanTrafficQueue(path)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		// --- 只有截断才尝试恢复。扫描器已经关闭文件，可在 Windows 上原子替换 ---
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		if _, err := s.recoverTruncatedQueueLocked(path, data); err != nil {
			return nil, err
		}
		info, err = os.Stat(path)
		if err != nil {
			return nil, err
		}
		records, err = scanTrafficQueue(path)
	}
	if err != nil {
		return nil, fmt.Errorf("读取计费队列: %w", err)
	}
	s.queue = trafficIndex{info: info, records: records}
	return records, nil
}

// --- 冷启动先校验整条队列，每次只解析一批，避免跳过损坏项推进计费水位 ---
func scanTrafficQueue(path string) ([]trafficRecord, error) {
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
	var raw json.RawMessage
	for dec.More() {
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		var batch protocol.TrafficReportPayload
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, fmt.Errorf("计费队列格式不兼容: %w", err)
		}
		if !hasBatchIdentity(&batch) {
			return nil, fmt.Errorf("计费队列第 %d 项缺少标识或序号", len(records)+1)
		}
		canonical, err := json.Marshal(batch)
		if err != nil {
			return nil, err
		}
		r := newTrafficRecord(batch.BatchID, dec.InputOffset()-int64(len(raw)), raw)
		r.canonical = bytes.Equal(raw, canonical)
		records = append(records, r)
	}
	end, err := dec.Token()
	if err != nil {
		return nil, err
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

func (s *SnapshotStore) replayIndex() ([]trafficRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingIndexLocked()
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
func (s *SnapshotStore) rewriteTrafficLocked(queue []trafficRecord, drop int, add *protocol.TrafficReportPayload) ([]trafficRecord, error) {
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
		if add != nil {
			data, err := json.Marshal(add)
			if err != nil {
				return err
			}
			if err := appendRecord(newTrafficRecord(add.BatchID, 0, data), data); err != nil {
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
	// --- 写入已经成功。取不到元数据时，下次访问重新扫描 ---
	info, _ := os.Stat(path)
	s.queue = trafficIndex{info: info, records: next}
	return next, nil
}
