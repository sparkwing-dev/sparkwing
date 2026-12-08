package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

// ResolveRunID resolves a stable ID or canonical positive team number without reading run contents.
func (t *Tenant) ResolveRunID(ctx context.Context, selector string) (string, error) {
	column, value := "id", any(selector)
	if number, err := strconv.ParseInt(selector, 10, 64); err == nil && number > 0 && strconv.FormatInt(number, 10) == selector {
		column, value = "number", number
	}
	var id string
	var retiring bool
	err := t.s.queryCommittedRow(ctx, "SELECT r.id,EXISTS (SELECT 1 FROM run_retirements m WHERE m.team = r.team AND m.run_id = r.id) FROM runs r WHERE r.team=? AND r."+column+"=?", t.team, value).Scan(&id, &retiring)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound("run", selector)
	}
	if err == nil && retiring {
		return "", retiringRunNotFound(id)
	}
	return id, err
}
