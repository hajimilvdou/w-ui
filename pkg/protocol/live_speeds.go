package protocol

import (
	"encoding/binary"
	"errors"
	"math"
)

// HeaderLiveSpeeds 表示双方支持紧凑用户速率及分段遥测。
const HeaderLiveSpeeds = "X-W-UI-Live-Speeds"

// --- 每行还原为五个整数，限制行数，不能仅按压缩后的长度分配内存 ---
const maxLiveRows = maxMessageBytes / (5 * 8)

var errInvalidSpeeds = errors.New("用户实时速率明细无效")

// --- 行数、用户 ID、上传、下载、连接数、在线 IP 数均为无符号变长整数 ---
func packSpeeds(rows []UserLiveSpeed) ([]byte, error) {
	data := make([]byte, 0, len(rows)*14+binary.MaxVarintLen64)
	data = binary.AppendUvarint(data, uint64(len(rows)))
	for _, row := range rows {
		if row.UpBps < 0 || row.DownBps < 0 || row.ActiveConns < 0 || row.OnlineIPs < 0 {
			return nil, errInvalidSpeeds
		}
		data = binary.AppendUvarint(data, uint64(row.UserID))
		data = binary.AppendUvarint(data, uint64(row.UpBps))
		data = binary.AppendUvarint(data, uint64(row.DownBps))
		data = binary.AppendUvarint(data, uint64(row.ActiveConns))
		data = binary.AppendUvarint(data, uint64(row.OnlineIPs))
	}
	return data, nil
}

// LiveEnvelope 按会话能力编码遥测。布尔值表示超限后只发送节点统计及测点，避免部分列表扭曲在线人数。
func (tp TelemetryPushPayload) LiveEnvelope(compact bool) (*Envelope, bool, error) {
	hasUsers := len(tp.UserSpeeds) > 0
	if len(tp.UserSpeeds) <= maxLiveRows {
		if compact && hasUsers {
			data, err := packSpeeds(tp.UserSpeeds)
			if err != nil {
				return nil, false, err
			}
			tp.PackedSpeeds, tp.UserSpeeds = data, nil
		}
		frame, err := tp.telemetryFrame(compact)
		if !errors.Is(err, ErrTelemetryTooLarge) || !hasUsers {
			return frame, false, err
		}
	}
	tp.UserSpeeds, tp.PackedSpeeds = nil, nil
	frame, err := tp.telemetryFrame(compact)
	return frame, true, err
}

func (tp TelemetryPushPayload) telemetryFrame(compact bool) (*Envelope, error) {
	frame, err := NewEnvelope(MsgTelemetryPush, "", tp)
	if err != nil {
		return nil, err
	}
	if !frame.needsParts() {
		return frame, nil
	}
	if compact {
		frame.ID, err = GenerateSecureToken(16)
		if err != nil {
			return nil, err
		}
	}
	if err := frame.validateParts(compact); err != nil {
		return nil, err
	}
	return frame, nil
}

// TakeLiveSpeeds 将新旧明细转为一次上报的只读索引，保留原顺序并释放传输缓冲。
func (tp *TelemetryPushPayload) TakeLiveSpeeds() (map[uint]UserLiveSpeed, []uint, error) {
	data, rows := tp.PackedSpeeds, tp.UserSpeeds
	tp.PackedSpeeds, tp.UserSpeeds = nil, nil
	if data == nil && len(rows) == 0 {
		return nil, nil, nil
	}
	count := len(rows)
	if data != nil {
		n, used := binary.Uvarint(data)
		if rows != nil || used <= 0 || n == 0 || n > maxLiveRows || n > uint64((len(data)-used)/5) {
			return nil, nil, errInvalidSpeeds
		}
		count = int(n)
		data = data[used:]
	}
	index := make(map[uint]UserLiveSpeed, count)
	order := make([]uint, count)
	for i := range count {
		var row UserLiveSpeed
		if rows != nil {
			row = rows[i]
		} else {
			var fields [5]uint64
			for j := range fields {
				v, used := binary.Uvarint(data)
				if used <= 0 {
					return nil, nil, errInvalidSpeeds
				}
				fields[j] = v
				data = data[used:]
			}
			if fields[0] > math.MaxUint || fields[1] > math.MaxInt64 || fields[2] > math.MaxInt64 || fields[3] > math.MaxInt || fields[4] > math.MaxInt {
				return nil, nil, errInvalidSpeeds
			}
			row = UserLiveSpeed{UserID: uint(fields[0]), UpBps: int64(fields[1]), DownBps: int64(fields[2]), ActiveConns: int(fields[3]), OnlineIPs: int(fields[4])}
		}
		order[i] = row.UserID
		index[row.UserID] = row
	}
	if len(data) != 0 || len(index) != count {
		return nil, nil, errInvalidSpeeds
	}
	return index, order, nil
}
