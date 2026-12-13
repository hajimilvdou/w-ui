package core

import "time"

// --- 到期时间随账号策略更新。读取时持有策略锁或用户锁，更新同时持有两把锁 ---
func (st *userState) expiredAt(now time.Time) bool {
	return !st.policy.ExpiresAt.IsZero() && !now.Before(st.policy.ExpiresAt)
}

func (st *userState) stopExpiryLocked() {
	if st.expiryTimer != nil {
		st.expiryTimer.Stop()
		st.expiryTimer = nil
	}
}

// --- 同一用户的会话共用一个计时器，最后一条会话退出时释放 ---
func (st *userState) scheduleExpiryLocked(now time.Time) {
	st.stopExpiryLocked()
	if deadline := st.policy.ExpiresAt; !deadline.IsZero() {
		st.expiryTimer = time.AfterFunc(deadline.Sub(now), st.expireSessions)
	}
}

func (st *userState) expireSessions() {
	st.mu.Lock()
	if st.expiryTimer == nil || st.first == nil {
		st.mu.Unlock()
		return
	}
	// 续期可能发生在旧回调等待锁期间。按最新时刻复核，也能处理系统校时和超长有效期。
	now := st.first.enforcer.nowFn()
	if !st.expiredAt(now) {
		st.scheduleExpiryLocked(now)
		st.mu.Unlock()
		return
	}
	st.stopExpiryLocked()
	sessions := st.appendSessionsLocked(nil)
	for _, h := range sessions {
		h.retiring.Store(true)
	}
	st.mu.Unlock()
	closeSessions(sessions)
}
