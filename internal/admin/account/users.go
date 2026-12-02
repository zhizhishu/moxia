package account

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// ListUsers is the administrator projection: ordinary account responses must not
// acquire the recent successful-login audit fields exposed by this list.
func ListUsers(ctx context.Context) ([]model.AdminUserResponse, error) {
	users, err := op.UserList(ctx)
	if err != nil {
		return nil, err
	}
	return model.NewAdminUserResponses(users), nil
}

func AdjustBalance(ctx context.Context, req model.UserBalanceAdjustRequest, actorID int) (model.UserBalanceAdjustResponse, error) {
	user, entry, err := op.UserBalanceAdjust(req, actorID, ctx)
	if err != nil {
		return model.UserBalanceAdjustResponse{}, err
	}
	return model.UserBalanceAdjustResponse{User: model.NewUserResponse(user), Log: entry}, nil
}
