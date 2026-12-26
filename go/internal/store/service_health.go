package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ServiceHealth deliberately excludes endpoints, credentials and probe output.
type ServiceHealth struct {
	Name      string     `json:"name"`
	Type      string     `json:"type"`
	Status    string     `json:"status"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

func healthRow(kind string, raw []byte) (ServiceHealth, error) {
	var row struct {
		ServiceHealth
		Health struct {
			State     string     `json:"state"`
			CheckedAt *time.Time `json:"checked_at"`
		} `json:"health"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return ServiceHealth{}, err
	}
	if kind != "connection" {
		row.Status, row.CheckedAt = row.Health.State, row.Health.CheckedAt
		row.Type = "storage"
		if kind == FeatureStoreConnectionKind {
			row.Type = "feature store"
		}
	}
	if row.Name == "" {
		return ServiceHealth{}, errors.New("missing service name")
	}
	return row.ServiceHealth, nil
}

func (s *Store) ServiceHealth(ctx context.Context, administrative bool) ([]ServiceHealth, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ServiceHealth
	for _, c := range s.data.Connections {
		out = append(out, ServiceHealth{c.Name, c.Type, c.Status, c.CheckedAt})
	}
	if administrative {
		for _, kind := range []string{StorageConnectionKind, FeatureStoreConnectionKind} {
			for _, doc := range s.data.Documents[kind] {
				item, err := healthRow(kind, doc.Payload)
				if err != nil {
					return nil, err
				}
				out = append(out, item)
			}
		}
	}
	return out, ctx.Err()
}

// A failed inventory read must never look like a healthy empty installation.
func (p *Postgres) ServiceHealth(ctx context.Context, administrative bool) ([]ServiceHealth, error) {
	kinds := []string{"connection"}
	if administrative {
		kinds = append(kinds, StorageConnectionKind, FeatureStoreConnectionKind)
	}
	rows, err := p.pool.Query(ctx, `SELECT kind,payload FROM platform_resources WHERE tenant_id=$1 AND kind=ANY($2::text[])`, p.tenant, kinds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ServiceHealth
	for rows.Next() {
		var kind string
		var raw []byte
		if err := rows.Scan(&kind, &raw); err != nil {
			return nil, err
		}
		item, err := healthRow(kind, raw)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
