package store

import (
	"context"
	"strings"
	"time"
)

// AuditQueryOptions filters audit log entries for Admin Console display.
type AuditQueryOptions struct {
	Action string
	Actor  string
	Role   string
	Query  string
	Limit  int
	Offset int
}

// RecordAudit inserts a structured audit log entry (best-effort, non-blocking error return ignored by callers).
func (s *Store) RecordAudit(ctx context.Context, actor, role, action, target, detail, clientIP, status string) {
	if s == nil {
		return
	}
	if role == "" {
		role = "admin"
	}
	if status == "" {
		status = "ok"
	}
	if len(detail) > 1000 {
		detail = detail[:1000]
	}
	entry := AuditLog{
		Actor:     strings.TrimSpace(actor),
		Role:      strings.TrimSpace(role),
		Action:    strings.TrimSpace(action),
		Target:    strings.TrimSpace(target),
		Detail:    strings.TrimSpace(detail),
		ClientIP:  strings.TrimSpace(clientIP),
		Status:    strings.TrimSpace(status),
		CreatedAt: time.Now().UTC(),
	}
	_ = s.DB().WithContext(ctx).Create(&entry).Error
}

// QueryAuditLogs returns paginated audit log entries in reverse chronological order plus total match count.
func (s *Store) QueryAuditLogs(ctx context.Context, opts AuditQueryOptions) ([]AuditLog, int64, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	q := s.ReadDB().WithContext(ctx).Model(&AuditLog{})
	if act := strings.TrimSpace(opts.Action); act != "" {
		q = q.Where("action = ?", act)
	}
	if actor := strings.TrimSpace(opts.Actor); actor != "" {
		q = q.Where("actor = ?", actor)
	}
	if role := strings.TrimSpace(opts.Role); role != "" {
		q = q.Where("role = ?", role)
	}
	if kw := strings.TrimSpace(opts.Query); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("actor LIKE ? OR action LIKE ? OR target LIKE ? OR detail LIKE ? OR client_ip LIKE ?", like, like, like, like, like)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []AuditLog
	if err := q.Order("id desc").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}
