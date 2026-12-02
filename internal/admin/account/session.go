package account

import (
	"context"
	"errors"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// IssueToken is the session-signing capability, not an HTTP adapter.
type IssueToken func(model.User, int) (string, string, error)

type tokenFailure struct{ cause error }

func (e *tokenFailure) Error() string { return e.cause.Error() }
func (e *tokenFailure) Unwrap() error { return e.cause }

func TokenFailed(err error) bool {
	var failure *tokenFailure
	return errors.As(err, &failure)
}

// Login reads trusted audit metadata only after verification and token issuance.
// Keeping the metadata callback lazy preserves IP, clock and context evaluation
// order, including the absence of audit work on either authentication failure.
func Login(req model.UserLogin, issue IssueToken, metadata func() (string, int64, context.Context)) (model.UserLoginResponse, error) {
	user, err := op.UserVerify(req.Username, req.Password)
	if err != nil {
		return model.UserLoginResponse{}, err
	}
	token, expire, err := issue(user, req.Expire)
	if err != nil {
		return model.UserLoginResponse{}, &tokenFailure{cause: err}
	}
	ip, loginAt, ctx := metadata()
	if recordErr := op.UserRecordWebLogin(user.ID, ip, loginAt, ctx); recordErr != nil {
		log.Warnf("failed to record the latest web login of user %d: %v", user.ID, recordErr)
	}
	return model.UserLoginResponse{Token: token, ExpireAt: expire, User: model.NewUserResponse(user)}, nil
}

func RegistrationOptions() model.UserRegistrationOptions {
	return op.UserRegistrationOptions()
}

// SendVerificationCode grants the admin rate-limit scope only to a verified
// administrator. A nil bearer means no eligible bearer credential was supplied.
func SendVerificationCode(email, ip string, bearer *string, verify func(string) (model.User, bool)) error {
	isAdmin := false
	if bearer != nil {
		if user, ok := verify(*bearer); ok && user.IsAdmin() {
			isAdmin = true
		}
	}
	return op.SendEmailVerificationCode(email, ip, isAdmin)
}

// Register deliberately leaves the newly registered account committed if token
// issuance fails; registration and session creation were never one transaction.
func Register(req model.UserRegister, registerIP string, ctx context.Context, issue IssueToken) (model.UserLoginResponse, error) {
	user, err := op.UserRegister(req, registerIP, ctx)
	if err != nil {
		return model.UserLoginResponse{}, err
	}
	token, expire, err := issue(user, req.Expire)
	if err != nil {
		return model.UserLoginResponse{}, &tokenFailure{cause: err}
	}
	return model.UserLoginResponse{Token: token, ExpireAt: expire, User: model.NewUserResponse(user)}, nil
}
