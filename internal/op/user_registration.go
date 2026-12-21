package op

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var (
	dummyPasswordOnce sync.Once
	dummyPasswordHash []byte
)

func dummyUserPasswordHash() []byte {
	dummyPasswordOnce.Do(func() {
		// This fixed input is never an account credential.
		hash, err := bcrypt.GenerateFromPassword([]byte("moxia-no-account"), bcrypt.DefaultCost)
		if err != nil {
			panic("cannot initialize dummy password hash")
		}
		dummyPasswordHash = hash
	})
	return dummyPasswordHash
}

func UserVerify(username, password string) (model.User, error) {
	user, err := UserGetByUsername(username)
	if err != nil {
		_ = bcrypt.CompareHashAndPassword(dummyUserPasswordHash(), []byte(password))
		return model.User{}, fmt.Errorf("incorrect username")
	}
	if !user.IsActive() {
		_ = bcrypt.CompareHashAndPassword(dummyUserPasswordHash(), []byte(password))
		return model.User{}, fmt.Errorf("user disabled")
	}
	if err := user.ComparePassword(password); err != nil {
		return model.User{}, fmt.Errorf("incorrect password")
	}
	return user, nil
}

func UserRegistrationOptions() model.UserRegistrationOptions {
	open, err := SettingGetBool(model.SettingKeyUserRegistrationEnabled)
	if err != nil {
		open = false
	}
	emailVerification, err := SettingGetBool(model.SettingKeyEmailVerificationEnabled)
	if err != nil {
		emailVerification = false
	}
	return model.UserRegistrationOptions{
		OpenRegistration:         open,
		InviteRequired:           !open,
		EmailVerificationEnabled: emailVerification,
	}
}

func UserRegister(req model.UserRegister, registerIP string, ctx context.Context) (model.User, error) {
	username := strings.TrimSpace(req.Username)
	password := strings.TrimSpace(req.Password)
	inviteCode := strings.TrimSpace(req.InviteCode)
	if username == "" {
		return model.User{}, fmt.Errorf("username is required")
	}
	if password == "" {
		return model.User{}, fmt.Errorf("password is required")
	}

	options := UserRegistrationOptions()
	if inviteCode == "" && !options.OpenRegistration {
		return model.User{}, fmt.Errorf("invite code is required")
	}

	email := strings.TrimSpace(strings.ToLower(req.Email))
	if options.EmailVerificationEnabled {
		if email == "" {
			return model.User{}, fmt.Errorf("email is required")
		}
		if !validateEmail(email) {
			return model.User{}, fmt.Errorf("invalid email address")
		}
		code := strings.TrimSpace(req.VerificationCode)
		if code == "" {
			return model.User{}, fmt.Errorf("verification code is required")
		}
		if !VerifyEmailCode(email, code) {
			return model.User{}, fmt.Errorf("invalid or expired verification code")
		}
	}

	registerIP = normalizeRequestIP(registerIP)
	var registeredUser model.User
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if email != "" {
			var emailCount int64
			if err := tx.Model(&model.User{}).Where("email = ?", email).Count(&emailCount).Error; err != nil {
				return err
			}
			if emailCount > 0 {
				return fmt.Errorf("email already registered")
			}
		}
		user := model.User{
			Username:      username,
			Password:      password,
			Role:          model.UserRoleUser,
			Status:        model.UserStatusActive,
			RegisterIP:    registerIP,
			Email:         email,
			EmailVerified: options.EmailVerificationEnabled && email != "",
		}
		if err := user.HashPassword(); err != nil {
			return err
		}
		if err := tx.Create(&user).Error; err != nil {
			return fmt.Errorf("failed to create user: %w", err)
		}
		user.Normalize()

		if inviteCode != "" {
			redeemedUser, err := applyRedeemCodeTx(tx, inviteCode, user)
			if err != nil {
				return err
			}
			user = redeemedUser
		}

		registeredUser = user
		return nil
	})
	if err != nil {
		return model.User{}, err
	}
	userCache.Set(registeredUser.ID, registeredUser)
	userNameIDMap.Set(normalizeUsername(registeredUser.Username), registeredUser.ID)
	if options.EmailVerificationEnabled && email != "" {
		ConsumeEmailCode(email)
	}
	// 未指派的注册**不授予任何档位**（任务书 §1.1）：主档与附加档都只能由管理员显式授予，
	// 这里不再把站点默认方案挂到新用户名下。登录照旧（UserVerify 不看档位），只是还没法转发。
	attachUserAccessPlans(&registeredUser)
	return registeredUser, nil
}
