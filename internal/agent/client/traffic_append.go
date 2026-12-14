package client

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
)

// --- 大队列连续入队时才值得多同步一次。存在已确认前缀时仍需合并主文件 ---
const trafficAppendMinSize = 4 << 20

func (q trafficIndex) canAppend(queue []trafficRecord, add encodedTraffic) bool {
	if len(queue) == 0 || len(queue) != len(q.records) || !add.record.replayable {
		return false
	}
	if q.info.Size() < trafficAppendMinSize || int64(len(add.data)) > q.info.Size()/2 {
		return false
	}
	last := queue[len(queue)-1]
	if last.offset+int64(last.size)+1 != q.info.Size() {
		return false
	}
	// --- 截断恢复要求完整的计费标识。旧格式或含未知字段的队列沿用原子替换 ---
	for _, r := range queue {
		if !r.canonical || !r.replayable {
			return false
		}
	}
	return true
}

// --- 追加前核对同文件身份、队尾记录摘要与数组结束符，避免大队列每次追加都全文件重算 SHA-256 ---
// 较早批次在读取重放或合并时仍会逐条校验摘要。
func (q trafficIndex) verifyAppendTarget(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !sameTrafficFile(q.info, info) || len(q.records) == 0 {
		return errors.New("计费队列已被替换")
	}
	if _, err := q.records[len(q.records)-1].read(f, nil); err != nil {
		return err
	}
	var end [1]byte
	if _, err := f.ReadAt(end[:], info.Size()-1); err != nil {
		return err
	}
	if end[0] != ']' {
		return errors.New("计费队列缺少结束标记")
	}
	return nil
}

// --- 重试位先持久化完整新批次，再替换数组尾部。进程中断后按批次标识恢复或去重 ---
func (s *SnapshotStore) appendTrafficLocked(queue []trafficRecord, add encodedTraffic) error {
	path := filepath.Join(s.dataDir, pendingTrafficFileName)
	retry := filepath.Join(s.dataDir, deferredTrafficFileName)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := s.queue.verifyAppendTarget(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := atomicWriteFile(retry, add.data); err != nil {
		_ = f.Close()
		return err
	}
	size := s.queue.info.Size()
	s.queue = trafficIndex{}
	if err := writeTrafficTail(f, size, add.data); err != nil {
		// --- 写入失败时尽量还原旧数组，保留已同步的重试文件 ---
		if restoreErr := errors.Join(restoreTrafficTail(f, size), f.Close()); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("还原计费队尾: %w", restoreErr))
		}
		log.Printf("[agent] 追加计费队列失败，新批次已保存在重试文件: %v", err)
		return nil
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭追加后的计费队列: %w", err)
	}
	add.record.offset = size
	next := append(slices.Clip(queue), add.record)
	info, _ := os.Stat(path)
	s.queue = trafficIndex{info: info, records: next}
	if err := os.Remove(retry); err != nil {
		log.Printf("[agent] 清理已追加的计费重试文件失败: %v", err)
	}
	return nil
}

func writeTrafficTail(f *os.File, size int64, raw []byte) error {
	if _, err := f.WriteAt([]byte{','}, size-1); err != nil {
		return err
	}
	if _, err := f.WriteAt(append(raw, ']'), size); err != nil {
		return err
	}
	return f.Sync()
}

func restoreTrafficTail(f *os.File, size int64) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte{']'}, size-1); err != nil {
		return err
	}
	return f.Sync()
}
