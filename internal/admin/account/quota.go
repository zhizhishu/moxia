package account

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// SaveLimits publishes a policy before reading its current status. Read failures
// are separate from save failures because the policy may already be committed.
func SaveLimits(ctx context.Context, userID int, policy model.UserQuotaPolicy) (model.UserQuotaStatus, bool, error) {
	policy.UserID = userID
	if _, err := op.UserQuotaPolicySave(ctx, policy); err != nil {
		return model.UserQuotaStatus{}, false, err
	}
	state, err := op.UserQuotaStatusGet(ctx, userID)
	return state, true, err
}
