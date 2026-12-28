package account

import (
	"context"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// PauseUser records an administrator pause (manual or scheduled) for a user or
// one server-derived client session. It never disables the account itself.
func PauseUser(ctx context.Context, req model.UserPauseCreateRequest, actorID int, actorName string) (model.UserPauseView, error) {
	now := time.Now()
	row, err := op.UserPauseCreate(ctx, req, actorID, actorName, now)
	if err != nil {
		return model.UserPauseView{}, err
	}
	return model.NewUserPauseView(row, now.Unix()), nil
}

// ResumePause lifts matching pauses and records the administrator and time.
// Resume never replays a request that was rejected while the pause was active.
func ResumePause(ctx context.Context, req model.UserPauseResumeRequest, actorID int, actorName string) (model.UserPauseResumeResult, error) {
	return op.UserPauseResume(ctx, req, actorID, actorName, time.Now())
}

// ListPauses is the administrator listing of pause rows and their state.
func ListPauses(ctx context.Context, userID int, includeHistory bool) ([]model.UserPauseView, error) {
	return op.UserPauseList(ctx, userID, includeHistory, time.Now())
}
