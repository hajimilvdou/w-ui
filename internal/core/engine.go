package core

import (
	"context"

	"w-ui/pkg/protocol"
)

// TrafficDelta holds raw byte counts transferred by one user on one inbound since last snapshot.
type TrafficDelta struct {
	UserID    uint
	InboundID uint
	UpBytes   int64
	DownBytes int64
}

// RuntimeStats summarizes live proxy kernel counters for telemetry reporting.
type RuntimeStats struct {
	XrayBootID  string
	ActiveConns int
	OnlineUsers int
	ProxyBytes  int64
	ChainBytes  int64
	UserSpeeds  []protocol.UserLiveSpeed
}

// CoreEngine isolates proxy kernel operations so V1 embeds Xray-core
// while V2 can plug in sing-box without touching Master or Agent business logic.
type CoreEngine interface {
	// Start initializes and launches the embedded proxy kernel with the given config.
	Start(ctx context.Context, cfg *protocol.ConfigSyncPayload) error

	// Reload applies updated inbounds/chains/users with minimal disruption.
	Reload(ctx context.Context, cfg *protocol.ConfigSyncPayload) error

	// Stop gracefully shuts down the embedded proxy kernel and closes active connections.
	Stop() error

	// AddUser hot-adds or updates a user across specified inbound tags without restarting the kernel.
	AddUser(inboundTags []string, u protocol.UserPolicy) error

	// RemoveUser hot-removes a user and terminates their active connections.
	RemoveUser(inboundTags []string, userID uint) error

	// SetBlockedUsers updates the authoritative blocked user set (e.g. from traffic.ack fallback)
	// and immediately disconnects any matching active sessions.
	SetBlockedUsers(blockedKeys []string)

	// SnapshotTrafficDelta atomically reads and resets accumulated per-user traffic counters.
	SnapshotTrafficDelta() []TrafficDelta

	// ActiveStats returns current active connection counts and optional live per-user speeds.
	ActiveStats(includeUserSpeeds bool) RuntimeStats
}
