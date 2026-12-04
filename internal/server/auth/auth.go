package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/conf"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/golang-jwt/jwt/v5"
)

// APIKeySecretPrefix 是本次构建签发/接受 API Key 的前缀（sk-moxia-）。
// LegacyAPIKeySecretPrefix 是旧构建签发的旧名前缀（sk-octopus-）：**只读兼容**，
// 新 Key 一律用新前缀，旧前缀仅在该 Key 仍逐字存在于库里、且兼容开关打开时可用
// （见 middleware.ValidateAPIKey）。前缀本身认证不了任何东西。
const (
	APIKeySecretPrefix       = "sk-" + conf.APP_NAME + "-"
	LegacyAPIKeySecretPrefix = "sk-" + conf.LEGACY_APP_NAME + "-"
)

// JWTIssuer 是登录 JWT 的 iss。
//
// 改名只影响**新签发**的令牌：校验端从不检查 iss（见 VerifyJWTToken，只验签名、
// exp 必需、sub/user_id 一致），所以改名不会被旧会话当成无效令牌——这里刻意不新增
// issuer 检查，那会把改名变成一次全体掉线，也会收紧既有校验口径。
const JWTIssuer = conf.APP_NAME

type Claims struct {
	UserID   int            `json:"user_id"`
	Username string         `json:"username"`
	Role     model.UserRole `json:"role"`
	jwt.RegisteredClaims
}

// maxJWTTTL is the ceiling on how long a login/register token may live. The -1 branch
// below already meant "30 days"; any caller-supplied expire is clamped to the same
// ceiling so a request body can never mint a token valid for centuries (or overflow the
// time.Duration multiplication into a garbage value).
const maxJWTTTL = 30 * 24 * time.Hour

// defaultJWTTTL is the TTL for expire omitted/0 and for any nonsense value.
const defaultJWTTTL = 15 * time.Minute

func GenerateJWTToken(user model.User, expiresMin int) (string, string, error) {
	now := time.Now()
	ttl := defaultJWTTTL
	switch {
	case expiresMin == -1:
		ttl = maxJWTTTL
	case expiresMin > 0:
		// Compare in minutes BEFORE converting, so no value can overflow the
		// time.Duration(int64) multiplication.
		minutes := int64(expiresMin)
		if maxMinutes := int64(maxJWTTTL / time.Minute); minutes > maxMinutes {
			minutes = maxMinutes
		}
		ttl = time.Duration(minutes) * time.Minute
	}
	claims := &Claims{
		UserID:   user.ID,
		Username: user.Username,
		Role:     user.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			Issuer:    JWTIssuer,
			Subject:   fmt.Sprintf("%d", user.ID),
		},
	}
	secret := userTokenSecret(user)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		return "", "", err
	}
	return token, claims.ExpiresAt.Format(time.RFC3339), nil
}

func VerifyJWTToken(token string) (model.User, bool) {
	var unverified Claims
	_, _, err := jwt.NewParser().ParseUnverified(token, &unverified)
	if err != nil || unverified.UserID <= 0 {
		return model.User{}, false
	}

	user, err := op.UserGet(unverified.UserID)
	if err != nil || !user.IsActive() {
		return model.User{}, false
	}

	claims := &Claims{}
	// WithExpirationRequired: an exp-less token must never verify. Tokens minted before
	// this guard (and any hand-built one) would otherwise be valid forever, because the
	// default validator only checks exp when it is present.
	jwtToken, err := jwt.ParseWithClaims(token, claims, func(token *jwt.Token) (interface{}, error) {
		return []byte(userTokenSecret(user)), nil
	}, jwt.WithExpirationRequired())
	if err != nil || !jwtToken.Valid {
		return model.User{}, false
	}
	if claims.UserID != user.ID {
		return model.User{}, false
	}
	return user, true
}

func userTokenSecret(user model.User) string {
	return user.Username + user.Password
}

// adminAccessTokenMinLen refuses a configured token shorter than this so a stray or
// weak value cannot silently become an admin bypass.
const adminAccessTokenMinLen = 24

// VerifyAdminAccessToken validates a long-lived admin access token — an alternative
// to a login JWT for automation/CLI. On a match it returns the real default admin
// user so downstream handlers see a genuine user ID (not a synthetic one). The token
// comes from SettingKeyAdminToken, falling back to the <APP>_ADMIN_TOKEN env var so a
// fresh public-repo deployment can inject it without hardcoding. Security invariants:
//   - empty configured token = feature DISABLED, never a backdoor;
//   - a token shorter than adminAccessTokenMinLen is refused;
//   - constant-time comparison avoids leaking the token via timing.
func VerifyAdminAccessToken(token string) (model.User, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return model.User{}, false
	}
	configured, err := op.SettingGetString(model.SettingKeyAdminToken)
	if err != nil {
		configured = ""
	}
	configured = strings.TrimSpace(configured)
	if configured == "" {
		configured = strings.TrimSpace(conf.Env("ADMIN_TOKEN"))
	}
	if len(configured) < adminAccessTokenMinLen {
		return model.User{}, false
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(configured)) != 1 {
		return model.User{}, false
	}
	admin, err := op.UserDefaultAdmin(context.Background())
	if err != nil {
		return model.User{}, false
	}
	return admin, true
}

func GenerateAPIKey() string {
	const keyChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, 48)
	maxI := big.NewInt(int64(len(keyChars)))
	for i := range b {
		n, err := rand.Int(rand.Reader, maxI)
		if err != nil {
			return ""
		}
		b[i] = keyChars[n.Int64()]
	}
	return APIKeySecretPrefix + string(b)
}
