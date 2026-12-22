// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"time"
)

// maxRateKeys bounds how many busy keys one scope tracks.
const maxRateKeys = 10000

// Allow takes one token from key's bucket in scope: burst tokens, refilled
// one every `every`. The bucket is in the database, so all hub replicas
// share it. While a scope has maxRateKeys busy keys, new ones are refused
// until some refill, so a flood can't reset anyone's limit (ADR-0027 §4).
func (s *Store) Allow(ctx context.Context, scope, key string, burst int, every time.Duration) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO engine.rate_limits AS r (scope, key, full_at)
		SELECT $1, $2, now() + $3::interval
		WHERE EXISTS (SELECT 1 FROM engine.rate_limits WHERE scope = $1 AND key = $2)
		   OR (SELECT count(*) FROM engine.rate_limits WHERE scope = $1 AND full_at > now()) < $5
		ON CONFLICT (scope, key) DO UPDATE SET full_at = greatest(r.full_at, now()) + $3::interval
		WHERE greatest(r.full_at, now()) + $3::interval <= now() + $4 * $3::interval`,
		scope, key, every, burst, maxRateKeys)
	return err == nil && tag.RowsAffected() == 1, err
}
