package webapi

import (
	"time"

	"craftwarden/internal/auth"
)

const auditPage = 100 // entries

// auditRoutes shows the audit log to admins and to whom they allow.
func (a *API) auditRoutes() {
	a.Handle("GET /api/audit", auth.PermAudit, func(c *Call) (any, error) {
		q := c.R.URL.Query()
		query := auth.AuditQuery{User: q.Get("user"), Server: q.Get("server"), Text: q.Get("q"), Limit: auditPage}
		query.Before, _ = time.Parse(time.RFC3339Nano, q.Get("before"))
		entries, more, err := a.Audit.Read(query)
		if err != nil {
			return nil, err
		}
		return struct {
			Entries []auth.AuditEntry `json:"entries"`
			More    bool              `json:"more"` // there are older ones
		}{entries, more}, nil
	})
}
