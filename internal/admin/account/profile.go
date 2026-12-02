package account

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

func ChangePassword(userID int, req model.UserChangePassword) error {
	return op.UserChangePassword(userID, req.OldPassword, req.NewPassword)
}

func ChangeUsername(userID int, req model.UserChangeUsername) error {
	return op.UserChangeUsername(userID, req.NewUsername)
}

// Profile is the ordinary account projection, without administrator audit fields.
func Profile(user model.User) model.UserResponse {
	return model.NewUserResponse(user)
}

func CheckInStatus(userID int, ctx context.Context) (model.UserCheckInStatus, error) {
	return op.UserCheckInStatus(userID, ctx)
}

func CheckIn(userID int, ctx context.Context) (model.UserCheckInResponse, error) {
	return op.UserCheckIn(userID, ctx)
}

func CreateUser(req model.UserCreateRequest, ctx context.Context) (model.UserResponse, error) {
	user, err := op.UserCreate(req, ctx)
	if err != nil {
		return model.UserResponse{}, err
	}
	return model.NewUserResponse(user), nil
}

func PatchUser(req model.UserPatchRequest, actorID int, ctx context.Context) (model.UserResponse, error) {
	user, err := op.UserPatch(req, actorID, ctx)
	if err != nil {
		return model.UserResponse{}, err
	}
	return model.NewUserResponse(user), nil
}

func ResetPassword(req model.UserResetPasswordRequest, ctx context.Context) error {
	return op.UserResetPassword(req.ID, req.Password, ctx)
}

func UpdateQuota(req model.UserQuotaUpdateRequest, actorID int, ctx context.Context) (model.UserResponse, error) {
	return PatchUser(LegacyQuotaPatch(req), actorID, ctx)
}
