package apikey

import (
	"database/sql"
	"time"
)

// OverviewKeyRecords returns every key with its quota and the usage row of its
// current period, read in one query on the read-only pool, for the admin
// overview's key counts. A key whose current period has no usage row yet
// (nothing used since the reset) reads as zero usage. Unlike Get it never
// rolls a period, so it writes nothing.
//
// Only identity, quota and usage are filled: the records carry no secret
// digest, prefix, last four characters or model access.
func (s *Service) OverviewKeyRecords(now time.Time) ([]Record, error) {
	if !s.OverviewReadable() {
		return nil, ErrUnavailable
	}
	now = now.UTC()
	rows, err := s.ro.Query(`SELECT k.id, k.name, k.enabled, k.expires_at,
		q.token_limit, q.credit_limit, q.request_limit, q.reset_policy,
		COALESCE(u.total_tokens,0), COALESCE(u.credits,0), COALESCE(u.requests_total,0), COALESCE(u.requests_reserved,0)
		FROM api_keys k
		JOIN api_key_quotas q ON q.key_id = k.id
		LEFT JOIN api_key_usage u ON u.key_id = k.id AND u.period = CASE q.reset_policy
			WHEN ? THEN ? WHEN ? THEN ? WHEN ? THEN ? ELSE ? END
		ORDER BY k.created_at, k.id`,
		ResetDaily, periodKey(ResetDaily, now), ResetWeekly, periodKey(ResetWeekly, now),
		ResetMonthly, periodKey(ResetMonthly, now), PeriodLifetime)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var rec Record
		var enabled int
		var expires sql.NullInt64
		if err := rows.Scan(&rec.Key.ID, &rec.Key.Name, &enabled, &expires,
			&rec.Quota.TokenLimit, &rec.Quota.CreditLimit, &rec.Quota.RequestLimit, &rec.Quota.ResetPolicy,
			&rec.Usage.TotalTokens, &rec.Usage.Credits, &rec.Usage.RequestsTotal, &rec.Usage.RequestsReserved); err != nil {
			return nil, err
		}
		rec.Key.Enabled = enabled == 1
		rec.Key.ExpiresAt = scanNullInt64(expires)
		rec.Usage.Period = usagePeriodFor(rec.Quota.ResetPolicy, now)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// QuotaLeftBelow reports whether any finite limit of the key has less than
// fraction of itself left in the current period. A key without limits never
// does.
func (r Record) QuotaLeftBelow(fraction float64) bool {
	if r.Quota.TokenLimit > 0 && float64(r.Quota.TokenLimit-r.Usage.TotalTokens) < fraction*float64(r.Quota.TokenLimit) {
		return true
	}
	if r.Quota.CreditLimit > 0 && r.Quota.CreditLimit-r.Usage.Credits < fraction*r.Quota.CreditLimit {
		return true
	}
	if r.Quota.RequestLimit > 0 &&
		float64(r.Quota.RequestLimit-r.Usage.RequestsTotal-r.Usage.RequestsReserved) < fraction*float64(r.Quota.RequestLimit) {
		return true
	}
	return false
}

// CountModelGroups returns how many model groups exist.
func (s *Service) CountModelGroups() (int, error) {
	if !s.OverviewReadable() {
		return 0, ErrUnavailable
	}
	var n int
	err := s.ro.QueryRow(`SELECT COUNT(*) FROM model_groups`).Scan(&n)
	return n, err
}
