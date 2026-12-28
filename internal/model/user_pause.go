package model

// Pause is an overlay that stops relay traffic for a user or one server-derived
// client session without changing User.Status (account disabling is a separate
// mechanism and is never used here). A pause is persisted so it survives a
// restart and can expire or be resumed by an administrator.
const (
	UserPauseScopeUser    = "user"
	UserPauseScopeSession = "session"

	UserPauseStateScheduled = "scheduled"
	UserPauseStateActive    = "active"
	UserPauseStateExpired   = "expired"
	UserPauseStateResumed   = "resumed"
)

// UserPause records one manual or scheduled pause and its administrator audit
// trail. Rows are never mutated except by resume (revoked_at/revoked_by), so the
// history remains readable after the pause expires or is lifted.
type UserPause struct {
	ID            int64  `json:"id" gorm:"primaryKey"`
	UserID        int    `json:"user_id" gorm:"index:idx_user_pause_lookup,priority:1;not null"`
	Scope         string `json:"scope" gorm:"size:16;index:idx_user_pause_lookup,priority:2;not null"`
	SessionKey    string `json:"session_key,omitempty" gorm:"size:128;index:idx_user_pause_lookup,priority:3;not null;default:''"`
	Reason        string `json:"reason,omitempty" gorm:"size:255"`
	StartAt       int64  `json:"start_at" gorm:"not null;default:0"`
	ExpiresAt     int64  `json:"expires_at,omitempty" gorm:"not null;default:0"`
	KeepInflight  bool   `json:"keep_inflight,omitempty" gorm:"not null;default:false"`
	CreatedBy     int    `json:"created_by" gorm:"not null;default:0"`
	CreatedByName string `json:"created_by_name,omitempty" gorm:"size:128"`
	CreatedAt     int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt     int64  `json:"updated_at" gorm:"autoUpdateTime"`
	RevokedAt     int64  `json:"revoked_at,omitempty" gorm:"not null;default:0;index"`
	RevokedBy     int    `json:"revoked_by,omitempty" gorm:"not null;default:0"`
	RevokedByName string `json:"revoked_by_name,omitempty" gorm:"size:128"`
}

func (UserPause) TableName() string { return "user_pauses" }

// UserPauseStateAt derives the lifecycle state at a unix timestamp. Active is
// the only state that blocks relay traffic.
func UserPauseStateAt(p UserPause, now int64) string {
	switch {
	case p.RevokedAt > 0:
		return UserPauseStateResumed
	case p.StartAt > now:
		return UserPauseStateScheduled
	case p.ExpiresAt > 0 && p.ExpiresAt <= now:
		return UserPauseStateExpired
	default:
		return UserPauseStateActive
	}
}

// ActiveAt reports whether this row blocks relay traffic at now.
func (p UserPause) ActiveAt(now int64) bool {
	return UserPauseStateAt(p, now) == UserPauseStateActive
}

// UserPauseView is the administrator projection: the persisted row plus its
// state at the listing instant.
type UserPauseView struct {
	UserPause
	State  string `json:"state"`
	Active bool   `json:"active"`
}

func NewUserPauseView(p UserPause, now int64) UserPauseView {
	state := UserPauseStateAt(p, now)
	return UserPauseView{UserPause: p, State: state, Active: state == UserPauseStateActive}
}

// UserPauseCreateRequest is the administrator pause body. StartAt defaults to
// now; ExpiresAt == 0 means the pause lasts until manual resume. KeepInflight
// retains currently running requests; the default (false) terminates them.
type UserPauseCreateRequest struct {
	UserID       int    `json:"user_id"`
	Scope        string `json:"scope"`
	SessionKey   string `json:"session_key,omitempty"`
	StartAt      int64  `json:"start_at,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	Reason       string `json:"reason,omitempty"`
	KeepInflight bool   `json:"keep_inflight,omitempty"`
}

// UserPauseResumeRequest targets either one pause row by ID, or every active
// pause matching UserID (+ optional Scope/SessionKey). Resume only lifts the
// pause; it never replays or re-dispatches a rejected request.
type UserPauseResumeRequest struct {
	ID         int64  `json:"id,omitempty"`
	UserID     int    `json:"user_id,omitempty"`
	Scope      string `json:"scope,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
}

type UserPauseResumeResult struct {
	Revoked int64           `json:"revoked"`
	Pauses  []UserPauseView `json:"pauses"`
}
