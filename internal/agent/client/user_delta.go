package client

import (
	"errors"
	"fmt"
	"slices"

	"w-ui/pkg/protocol"
)

// --- 内核已撤权时，即使入站清理失败也要保存新名单，同时保留失败回执 ---
func commitDeltaSnapshot(snap *protocol.ConfigSyncPayload, applyErr error, save func(*protocol.ConfigSyncPayload) error) error {
	if snap != nil {
		if err := save(snap); err != nil {
			return errors.Join(applyErr, fmt.Errorf("保存用户授权快照: %w", err))
		}
	}
	return applyErr
}

// --- 引擎在持锁期间传入独占副本，旧版全员名单已展开成显式用户 ID ---
func applyUserDeltaToConfig(snap *protocol.ConfigSyncPayload, delta protocol.UserDeltaPayload) {
	u := delta.User
	scoped := len(delta.InboundTags) > 0
	switch delta.Action {
	case protocol.UserDeltaUpsert:
		upsertSnapshotUser(snap, u)
		snap.BlockedUsers = slices.DeleteFunc(snap.BlockedUsers, func(key string) bool { return key == u.UUID })
		if !u.Enabled && u.UUID != "" {
			snap.BlockedUsers = append(snap.BlockedUsers, u.UUID)
		}
	case protocol.UserDeltaRemove:
		if !scoped {
			snap.Users = slices.DeleteFunc(snap.Users, func(user protocol.UserPolicy) bool { return user.UserID == u.UserID })
		}
	case protocol.UserDeltaBlock:
		// --- 指定入站的撤权只改对应名单。额度耗尽保留凭据，余额恢复后可继续使用 ---
		if scoped && !delta.QuotaOnly {
			break
		}
		for i := range snap.Users {
			user := &snap.Users[i]
			if user.UserID != u.UserID {
				continue
			}
			if delta.QuotaOnly {
				user.QuotaRemainingBytes, user.QuotaBilledBytes = -1, 0
			} else {
				user.Enabled = false
			}
		}
		if u.UUID != "" && !slices.Contains(snap.BlockedUsers, u.UUID) {
			snap.BlockedUsers = append(snap.BlockedUsers, u.UUID)
		}
		if delta.QuotaOnly {
			return
		}
	default:
		return
	}

	// --- 开通消息给出完整授权范围，移除消息仅指定要撤销的入站 ---
	tags := make(map[string]bool, len(delta.InboundTags))
	for _, tag := range delta.InboundTags {
		tags[tag] = true
	}
	for i := range snap.Inbounds {
		inb := &snap.Inbounds[i]
		selected := !scoped || tags[inb.Tag]
		if inb.UserIDs == nil || (!selected && delta.Action != protocol.UserDeltaUpsert) {
			continue
		}
		if delta.Action == protocol.UserDeltaUpsert && u.Enabled && selected {
			if !slices.Contains(inb.UserIDs, u.UserID) {
				inb.UserIDs = append(inb.UserIDs, u.UserID)
			}
		} else {
			inb.UserIDs = slices.DeleteFunc(inb.UserIDs, func(id uint) bool { return id == u.UserID })
		}
	}
}
