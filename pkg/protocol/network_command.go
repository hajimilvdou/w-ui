package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

var errCommandFields = errors.New("命令参数格式错误，请检查字段名称、类型及重复项")

// CancelTCPFitByID 使用独立动作名，避免旧节点忽略编号后取消当前任务。
const CancelTCPFitByID = "tcpfit_task_cancel_by_id"

// --- 只读取声明的字段。逐项消费字段名，避免重复键或 null 静默覆盖前面的值 ---
func readCommandFields(raw []byte, fields map[string]any) error {
	if !json.Valid(raw) {
		return errCommandFields
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return errCommandFields
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return errCommandFields
		}
		dst := fields[name]
		var value json.RawMessage
		if dst == nil || dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, dst) != nil {
			return errCommandFields
		}
		delete(fields, name)
	}
	return nil
}

// ParseCommandRequest 校验管理接口的命令和参数，在转发给旧节点之前拒绝错误请求。
func ParseCommandRequest(raw []byte) (CmdExecPayload, error) {
	var cmd CmdExecPayload
	if err := readCommandFields(raw, map[string]any{"action": &cmd.Action, "payload": &cmd.Payload}); err != nil || strings.TrimSpace(cmd.Action) == "" {
		return CmdExecPayload{}, errCommandFields
	}
	// --- 防止省略的参数在主控再次编码时变成显式 null ---
	if cmd.Payload == nil {
		cmd.Payload = json.RawMessage("{}")
	}
	if _, err := cmd.NetworkArgs(); err != nil {
		return CmdExecPayload{}, err
	}
	return cmd, nil
}

// NetworkCommandArgs 是主控和节点共用的网络维护参数，每条命令只允许自己的字段。
type NetworkCommandArgs struct {
	TaskID         string
	Role           string
	BWMbps, RTTMs  int
	EnableInitCWND *bool
	SaveName       string
	PurgeSwap      bool
	RateMbit       int
	Off            bool
	SizeGB         int
	Op, ID, Name   string
	Port           int
	Protocol       string
}

// NetworkArgs 在执行前校验网络维护命令，其他命令由对应处理器解码。
func (cmd CmdExecPayload) NetworkArgs() (NetworkCommandArgs, error) {
	var a NetworkCommandArgs
	if err := a.parse(cmd); err != nil {
		return NetworkCommandArgs{}, err
	}
	return a, nil
}

func (a *NetworkCommandArgs) parse(cmd CmdExecPayload) error {
	raw := cmd.Payload
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	switch cmd.Action {
	case "tcpfit_task_cancel":
		return errors.New("旧版取消请求缺少任务绑定，请刷新面板后重试")
	case CancelTCPFitByID:
		if err := readCommandFields(raw, map[string]any{"task_id": &a.TaskID}); err != nil {
			return err
		}
		if strings.TrimSpace(a.TaskID) == "" {
			return errors.New("取消任务需要任务编号")
		}
	case "rollback_network":
		return readCommandFields(raw, map[string]any{"purge_swap": &a.PurgeSwap})
	case "shape_network":
		var rate *int
		if err := readCommandFields(raw, map[string]any{"off": &a.Off, "rate_mbit": &rate}); err != nil {
			return err
		}
		if a.Off {
			if rate != nil {
				return errors.New("移除整形时不能同时指定速率")
			}
			return nil
		}
		if rate == nil || *rate < 1 || *rate > 40000 {
			return errors.New("请指定 1 至 40000 Mbit 的整形速率，或明确选择移除整形")
		}
		a.RateMbit = *rate
	case "harden_swap":
		if err := readCommandFields(raw, map[string]any{"size_gb": &a.SizeGB}); err != nil {
			return err
		}
		if a.SizeGB < 1 || a.SizeGB > 4 {
			return errors.New("Swap 大小应为 1 至 4 GB")
		}
	case "open_firewall_port":
		a.Protocol = "tcp"
		if err := readCommandFields(raw, map[string]any{"port": &a.Port, "protocol": &a.Protocol}); err != nil {
			return err
		}
		a.Protocol = strings.ToLower(strings.TrimSpace(a.Protocol))
		if a.Port < 1 || a.Port > 65535 || (a.Protocol != "tcp" && a.Protocol != "udp") {
			return errors.New("端口应为 1 至 65535，协议应为 TCP 或 UDP")
		}
	case "tcpfit_archives":
		if err := readCommandFields(raw, map[string]any{
			"op": &a.Op, "id": &a.ID, "name": &a.Name,
			"role": &a.Role, "bw_mbps": &a.BWMbps, "rtt_ms": &a.RTTMs,
		}); err != nil {
			return err
		}
		a.Op = strings.ToLower(strings.TrimSpace(a.Op))
		switch a.Op {
		case "list":
			return nil
		case "restore", "delete", "rename":
			if strings.TrimSpace(a.ID) == "" || (a.Op == "rename" && strings.TrimSpace(a.Name) == "") {
				return errors.New("请填写存档编号和重命名所需的名称")
			}
			return nil
		case "save":
			return a.validateTune()
		default:
			return errors.New("无效的存档操作")
		}
	case "tune_network":
		if err := readCommandFields(raw, map[string]any{
			"role": &a.Role, "bw_mbps": &a.BWMbps, "rtt_ms": &a.RTTMs,
			"enable_initcwnd": &a.EnableInitCWND, "save_name": &a.SaveName,
		}); err != nil {
			return err
		}
		return a.validateTune()
	}
	return nil
}

func (a *NetworkCommandArgs) validateTune() error {
	a.Role = strings.ToLower(strings.TrimSpace(a.Role))
	switch a.Role {
	case "", "proxy", "mixed", "bulk":
	default:
		return errors.New("无效的调优模式")
	}
	// --- 保留零值自动选择带宽和默认往返时延的约定 ---
	if a.BWMbps < 0 || a.BWMbps > 40000 || a.RTTMs < 0 || a.RTTMs > 2000 {
		return errors.New("带宽应为 0 至 40000 Mbps，往返时延应为 0 至 2000 毫秒")
	}
	return nil
}
