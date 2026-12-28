package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var (
	ErrUserPauseNotFound     = errors.New("user pause not found")
	ErrUserPauseInvalid      = errors.New("invalid user pause request")
	ErrUserPauseUserNotFound = errors.New("user pause user not found")
)

// The active-pause overlay is read on the relay hot path, so it is cached in
// process. Writes update the cache after the database commit; a cold process
// (including after a restart) loads non-revoked rows lazily on first use.
// Expiry is evaluated at match time from ExpiresAt, never by a background timer.
type userPauseCacheState struct {
	mu     sync.RWMutex
	loaded bool
	rows   map[int64]model.UserPause
}

// Serialize SQL and cache publication, including a simultaneous initial refresh.
var pauseUpdate sync.Mutex
var userPauseCache = &userPauseCacheState{rows: make(map[int64]model.UserPause)}

// UserPauseRefreshCache reloads the in-process pause overlay from the database.
func UserPauseRefreshCache(ctx context.Context) error {
	pauseUpdate.Lock()
	defer pauseUpdate.Unlock()
	return loadPauses(ctx)
}

func loadPauses(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if db.GetDB() == nil {
		return errors.New("database not initialized")
	}
	var rows []model.UserPause
	if err := db.GetDB().WithContext(ctx).Where("revoked_at = ?", 0).Find(&rows).Error; err != nil {
		return err
	}
	next := make(map[int64]model.UserPause, len(rows))
	for _, row := range rows {
		next[row.ID] = row
	}
	userPauseCache.mu.Lock()
	userPauseCache.rows = next
	userPauseCache.loaded = true
	userPauseCache.mu.Unlock()
	return nil
}

func resetUserPauseCacheForTest() {
	userPauseCache.mu.Lock()
	userPauseCache.rows = make(map[int64]model.UserPause)
	userPauseCache.loaded = false
	userPauseCache.mu.Unlock()
}

func ensureUserPauseCache(ctx context.Context) error {
	userPauseCache.mu.RLock()
	loaded := userPauseCache.loaded
	userPauseCache.mu.RUnlock()
	if loaded {
		return nil
	}
	pauseUpdate.Lock()
	defer pauseUpdate.Unlock()
	userPauseCache.mu.RLock()
	loaded = userPauseCache.loaded
	userPauseCache.mu.RUnlock()
	if loaded {
		return nil
	}
	return loadPauses(ctx)
}

func userPauseCachePut(row model.UserPause) {
	userPauseCache.mu.Lock()
	if userPauseCache.loaded {
		userPauseCache.rows[row.ID] = row
	}
	userPauseCache.mu.Unlock()
}

func userPauseCacheRemove(ids []int64) {
	if len(ids) == 0 {
		return
	}
	userPauseCache.mu.Lock()
	for _, id := range ids {
		delete(userPauseCache.rows, id)
	}
	userPauseCache.mu.Unlock()
}

// UserPauseActive reports whether a persisted pause currently blocks this
// principal. A missing identity (userID <= 0) never matches. A session-scope
// pause matches only the exact non-empty server-derived session key; when the
// request has no session key it is NOT widened to the whole user. User-scope
// pauses match on the server-derived user_id regardless of API key, request id
// or session id, so swapping those ids cannot bypass them.
func UserPauseActive(ctx context.Context, userID int, sessionKey string, now time.Time) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	if err := ensureUserPauseCache(ctx); err != nil {
		return false, err
	}
	nowUnix := now.Unix()
	userPauseCache.mu.RLock()
	defer userPauseCache.mu.RUnlock()
	for _, row := range userPauseCache.rows {
		if row.UserID != userID || !row.ActiveAt(nowUnix) {
			continue
		}
		switch row.Scope {
		case model.UserPauseScopeUser:
			return true, nil
		case model.UserPauseScopeSession:
			if sessionKey != "" && row.SessionKey == sessionKey {
				return true, nil
			}
		}
	}
	return false, nil
}

// Prompt fingerprints, installation/user identifiers and request trace IDs are
// routing hints, not session identifiers. Never widen a pause to these scopes.
func ReliablePauseSession(key string) bool {
	prefix, id, ok := strings.Cut(key, ":")
	if !ok || len(id) != 32 || strings.Trim(id, "abcdef0123456789") != "" {
		return false
	}
	switch prefix {
	case "thread", "codex-session", "conversation", "anthropic-session":
		return true
	}
	return false
}

func normalizeUserPauseReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > 255 {
		reason = string(r[:255])
	}
	return reason
}

// UserPauseCreate persists a new manual or scheduled pause and records the
// administrator and timestamp. It never changes users.status.
func UserPauseCreate(ctx context.Context, req model.UserPauseCreateRequest, actorID int, actorName string, now time.Time) (model.UserPause, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.UserID <= 0 {
		return model.UserPause{}, fmt.Errorf("%w: user_id is required", ErrUserPauseInvalid)
	}
	scope := strings.TrimSpace(req.Scope)
	sessionKey := strings.TrimSpace(req.SessionKey)
	switch scope {
	case model.UserPauseScopeUser:
		if sessionKey != "" {
			return model.UserPause{}, fmt.Errorf("%w: session_key is only valid for session scope", ErrUserPauseInvalid)
		}
	case model.UserPauseScopeSession:
		if sessionKey == "" {
			return model.UserPause{}, fmt.Errorf("%w: session_key is required for session scope", ErrUserPauseInvalid)
		}
		if !ReliablePauseSession(sessionKey) {
			return model.UserPause{}, fmt.Errorf("%w: session_key must be an explicit conversation or thread", ErrUserPauseInvalid)
		}
	default:
		return model.UserPause{}, fmt.Errorf("%w: scope must be user or session", ErrUserPauseInvalid)
	}
	startAt := req.StartAt
	if startAt == 0 {
		startAt = now.Unix()
	}
	if startAt < 0 {
		return model.UserPause{}, fmt.Errorf("%w: start_at must not be negative", ErrUserPauseInvalid)
	}
	if req.ExpiresAt < 0 {
		return model.UserPause{}, fmt.Errorf("%w: expires_at must not be negative", ErrUserPauseInvalid)
	}
	if req.ExpiresAt > 0 && req.ExpiresAt <= startAt {
		return model.UserPause{}, fmt.Errorf("%w: expires_at must be after start_at", ErrUserPauseInvalid)
	}
	if db.GetDB() == nil {
		return model.UserPause{}, errors.New("database not initialized")
	}
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.User{}).Where("id = ?", req.UserID).Count(&count).Error; err != nil {
		return model.UserPause{}, err
	}
	if count == 0 {
		return model.UserPause{}, ErrUserPauseUserNotFound
	}
	if actorName == "" {
		actorName = userActorName(actorID)
	}
	row := model.UserPause{
		UserID:        req.UserID,
		Scope:         scope,
		SessionKey:    sessionKey,
		Reason:        normalizeUserPauseReason(req.Reason),
		StartAt:       startAt,
		ExpiresAt:     req.ExpiresAt,
		KeepInflight:  req.KeepInflight,
		CreatedBy:     actorID,
		CreatedByName: actorName,
		CreatedAt:     now.Unix(),
		UpdatedAt:     now.Unix(),
	}
	pauseUpdate.Lock()
	defer pauseUpdate.Unlock()
	if err := db.WriteExec(ctx, func(conn *gorm.DB) error { return conn.Create(&row).Error }); err != nil {
		return model.UserPause{}, err
	}
	userPauseCachePut(row)
	return row, nil
}

// UserPauseResume lifts matching pause rows. Resume only records revocation; it
// does not replay or re-dispatch any request rejected while the pause was active.
func UserPauseResume(ctx context.Context, req model.UserPauseResumeRequest, actorID int, actorName string, now time.Time) (model.UserPauseResumeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if db.GetDB() == nil {
		return model.UserPauseResumeResult{}, errors.New("database not initialized")
	}
	if actorName == "" {
		actorName = userActorName(actorID)
	}
	pauseUpdate.Lock()
	defer pauseUpdate.Unlock()
	var rows []model.UserPause
	if req.ID > 0 {
		var row model.UserPause
		if err := db.GetDB().WithContext(ctx).Where("id = ?", req.ID).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.UserPauseResumeResult{}, ErrUserPauseNotFound
			}
			return model.UserPauseResumeResult{}, err
		}
		rows = append(rows, row)
	} else {
		if req.UserID <= 0 {
			return model.UserPauseResumeResult{}, fmt.Errorf("%w: id or user_id is required", ErrUserPauseInvalid)
		}
		scope := strings.TrimSpace(req.Scope)
		sessionKey := strings.TrimSpace(req.SessionKey)
		if scope != "" && scope != model.UserPauseScopeUser && scope != model.UserPauseScopeSession {
			return model.UserPauseResumeResult{}, fmt.Errorf("%w: scope must be user or session", ErrUserPauseInvalid)
		}
		if scope == model.UserPauseScopeSession && sessionKey == "" {
			return model.UserPauseResumeResult{}, fmt.Errorf("%w: session_key is required for session scope", ErrUserPauseInvalid)
		}
		if scope == model.UserPauseScopeUser && sessionKey != "" {
			return model.UserPauseResumeResult{}, fmt.Errorf("%w: session_key is only valid for session scope", ErrUserPauseInvalid)
		}
		q := db.GetDB().WithContext(ctx).Where("user_id = ? AND revoked_at = 0", req.UserID)
		if scope != "" {
			q = q.Where("scope = ?", scope)
		}
		if sessionKey != "" {
			q = q.Where("session_key = ?", sessionKey)
		}
		if err := q.Order("id ASC").Find(&rows).Error; err != nil {
			return model.UserPauseResumeResult{}, err
		}
	}
	result := model.UserPauseResumeResult{Pauses: make([]model.UserPauseView, 0, len(rows))}
	if len(rows) == 0 {
		return result, nil
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		if row.RevokedAt == 0 {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) > 0 {
		err := db.WriteExec(ctx, func(conn *gorm.DB) error {
			return conn.Model(&model.UserPause{}).Where("id IN ? AND revoked_at = 0", ids).
				Updates(map[string]any{
					"revoked_at":      now.Unix(),
					"revoked_by":      actorID,
					"revoked_by_name": actorName,
					"updated_at":      now.Unix(),
				}).Error
		})
		if err != nil {
			return model.UserPauseResumeResult{}, err
		}
		userPauseCacheRemove(ids)
	}
	for i := range rows {
		if rows[i].RevokedAt == 0 {
			rows[i].RevokedAt = now.Unix()
			rows[i].RevokedBy = actorID
			rows[i].RevokedByName = actorName
			rows[i].UpdatedAt = now.Unix()
			result.Revoked++
		}
		result.Pauses = append(result.Pauses, model.NewUserPauseView(rows[i], now.Unix()))
	}
	return result, nil
}

// UserPauseList returns persisted pause rows with their state at now. By
// default it lists every non-resumed row (active, scheduled and expired);
// includeHistory also returns resumed rows. It is an administrator-only view.
func UserPauseList(ctx context.Context, userID int, includeHistory bool, now time.Time) ([]model.UserPauseView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if db.GetDB() == nil {
		return nil, errors.New("database not initialized")
	}
	q := db.GetDB().WithContext(ctx).Model(&model.UserPause{})
	if userID > 0 {
		q = q.Where("user_id = ?", userID)
	}
	if !includeHistory {
		q = q.Where("revoked_at = 0 AND (expires_at = 0 OR expires_at > ?)", now.Unix())
	}
	var rows []model.UserPause
	if err := q.Order("id DESC").Limit(500).Find(&rows).Error; err != nil {
		return nil, err
	}
	views := make([]model.UserPauseView, 0, len(rows))
	nowUnix := now.Unix()
	for _, row := range rows {
		views = append(views, model.NewUserPauseView(row, nowUnix))
	}
	return views, nil
}
