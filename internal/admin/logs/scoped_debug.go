package logs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
)

const (
	ScopedDebugDefaultTTLSeconds = 300
	ScopedDebugMaxTTLSeconds     = 1800
)

var (
	ErrScopedDebugInvalidAPIKeyID = errors.New("api_key_id must be a positive integer")
	ErrScopedDebugInvalidTTL      = fmt.Errorf("ttl_seconds must be between 1 and %d", ScopedDebugMaxTTLSeconds)
	ErrScopedDebugAPIKeyNotFound  = errors.New("api key not found")
)

// ScopedDebugEntry is the admin-facing status of one active scoped debug grant.
// It deliberately carries only the numeric key id and timestamps, never key material.
type ScopedDebugEntry struct {
	APIKeyID         int   `json:"api_key_id"`
	EnabledAt        int64 `json:"enabled_at"`
	ExpiresAt        int64 `json:"expires_at"`
	RemainingSeconds int   `json:"remaining_seconds"`
}

// ScopedDebugSnapshot is the process-local status of admin-granted scoped debug.
type ScopedDebugSnapshot struct {
	DefaultTTLSeconds int                `json:"default_ttl_seconds"`
	MaxTTLSeconds     int                `json:"max_ttl_seconds"`
	Entries           []ScopedDebugEntry `json:"entries"`
}

// ScopedDebugDisableResult reports whether an active grant was removed.
type ScopedDebugDisableResult struct {
	APIKeyID int  `json:"api_key_id"`
	Disabled bool `json:"disabled"`
}

// EnableScopedDebug verifies the numeric API Key ID exists and grants that exact
// key short-term in-process diagnostic capture. ttlSeconds == 0 uses the default
// (ScopedDebugDefaultTTLSeconds); accepted range is 1..ScopedDebugMaxTTLSeconds.
// Grants are memory-only (restart resets them) and reuse the existing scoped
// safe recorder without changing log_mode or persisted settings.
func EnableScopedDebug(ctx context.Context, apiKeyID, ttlSeconds int) (ScopedDebugEntry, error) {
	if apiKeyID <= 0 {
		return ScopedDebugEntry{}, ErrScopedDebugInvalidAPIKeyID
	}
	if ttlSeconds == 0 {
		ttlSeconds = ScopedDebugDefaultTTLSeconds
	}
	if ttlSeconds < 1 || ttlSeconds > ScopedDebugMaxTTLSeconds {
		return ScopedDebugEntry{}, ErrScopedDebugInvalidTTL
	}
	if _, err := op.APIKeyGet(apiKeyID, ctx); err != nil {
		return ScopedDebugEntry{}, ErrScopedDebugAPIKeyNotFound
	}
	grant, err := relay.EnableScopedDebugGrant(apiKeyID, time.Duration(ttlSeconds)*time.Second)
	if err != nil {
		return ScopedDebugEntry{}, err
	}
	return scopedDebugEntryFromGrant(grant, time.Now()), nil
}

// DisableScopedDebug closes a grant early; it does not require the API key to
// still exist so a deleted key can always be cleaned up.
func DisableScopedDebug(apiKeyID int) (ScopedDebugDisableResult, error) {
	if apiKeyID <= 0 {
		return ScopedDebugDisableResult{}, ErrScopedDebugInvalidAPIKeyID
	}
	disabled, err := relay.DisableScopedDebugGrant(apiKeyID)
	if err != nil {
		return ScopedDebugDisableResult{}, err
	}
	return ScopedDebugDisableResult{APIKeyID: apiKeyID, Disabled: disabled}, nil
}

// ScopedDebugStatus returns only process-local grants; expired grants are
// dropped by the relay snapshot.
func ScopedDebugStatus() ScopedDebugSnapshot {
	grants := relay.ListScopedDebugGrants()
	now := time.Now()
	entries := make([]ScopedDebugEntry, 0, len(grants))
	for _, grant := range grants {
		entry := scopedDebugEntryFromGrant(grant, now)
		if entry.RemainingSeconds <= 0 {
			continue
		}
		entries = append(entries, entry)
	}
	return ScopedDebugSnapshot{
		DefaultTTLSeconds: ScopedDebugDefaultTTLSeconds,
		MaxTTLSeconds:     ScopedDebugMaxTTLSeconds,
		Entries:           entries,
	}
}

func scopedDebugEntryFromGrant(grant relay.ScopedDebugGrant, now time.Time) ScopedDebugEntry {
	remaining := grant.ExpiresAt.Sub(now)
	remainingSeconds := 0
	if remaining > 0 {
		remainingSeconds = int((remaining + time.Second - 1) / time.Second)
	}
	return ScopedDebugEntry{
		APIKeyID:         grant.APIKeyID,
		EnabledAt:        grant.EnabledAt.Unix(),
		ExpiresAt:        grant.ExpiresAt.Unix(),
		RemainingSeconds: remainingSeconds,
	}
}
