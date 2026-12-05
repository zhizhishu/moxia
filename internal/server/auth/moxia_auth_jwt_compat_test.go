package auth

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 这些用例钉住改名后的令牌与密钥口径（方案 B 车道 A）：
//
//   - 新签发的登录令牌 iss = "moxia"；
//   - 改名**不**影响存量会话：校验端从来不检查 iss，只验签名、exp（必需）与
//     sub/user_id 一致，所以旧令牌（iss=octopus）照旧通过；
//   - 这条「不检查 iss」是刻意保留的，不是漏做：加了 iss 检查等于让一次改名把所有人
//     踢下线。所以这里同时钉住「旧 iss 也仍然受同样严格的签名/时间校验」——旧 iss
//     不是一条绕过时间的后门。

func signClaims(t *testing.T, claims *Claims, secret string) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return token
}

func claimsFor(userID int, username, issuer string, ttl time.Duration) *Claims {
	now := time.Now()
	claims := &Claims{UserID: userID, Username: username}
	claims.RegisteredClaims = jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		Subject:   fmt.Sprintf("%d", userID),
		Issuer:    issuer,
	}
	if ttl != 0 {
		claims.ExpiresAt = jwt.NewNumericDate(now.Add(ttl))
	}
	return claims
}

func TestGenerateJWTTokenIssuesMoxiaIssuer(t *testing.T) {
	user := setupAuthTestDB(t, "issuer-user")

	token, expiresAt, err := GenerateJWTToken(user, 15)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if expiresAt == "" {
		t.Fatal("expiry string must be returned")
	}

	var unverified Claims
	if _, _, err := jwt.NewParser().ParseUnverified(token, &unverified); err != nil {
		t.Fatalf("parse unverified: %v", err)
	}
	if unverified.Issuer != "moxia" {
		t.Fatalf("new sessions must carry iss=moxia, got %q", unverified.Issuer)
	}
	if unverified.ExpiresAt == nil {
		t.Fatal("new sessions must carry exp")
	}
	if _, ok := VerifyJWTToken(token); !ok {
		t.Fatal("a freshly minted moxia token must verify")
	}
}

func TestVerifyJWTKeepsLegacyOctopusSessions(t *testing.T) {
	user := setupAuthTestDB(t, "legacy-issuer-user")
	secret := userTokenSecret(user)

	legacy := signClaims(t, claimsFor(user.ID, user.Username, "octopus", 15*time.Minute), secret)
	if _, ok := VerifyJWTToken(legacy); !ok {
		t.Fatal("a session minted before the rename (iss=octopus) must keep working")
	}

	// Same claims, tampered signature: rejected. The legacy issuer buys no leniency.
	tampered := legacy[:len(legacy)-2] + "ab"
	if tampered == legacy {
		tampered = legacy[:len(legacy)-2] + "cd"
	}
	if _, ok := VerifyJWTToken(tampered); ok {
		t.Fatal("a tampered legacy session must be rejected")
	}

	// Same claims, expired: rejected.
	expired := signClaims(t, claimsFor(user.ID, user.Username, "octopus", -time.Minute), secret)
	if _, ok := VerifyJWTToken(expired); ok {
		t.Fatal("an expired legacy session must be rejected")
	}

	// Same claims without exp: rejected (the WithExpirationRequired guard is issuer-blind).
	noExp := signClaims(t, claimsFor(user.ID, user.Username, "octopus", 0), secret)
	if _, ok := VerifyJWTToken(noExp); ok {
		t.Fatal("a legacy session without exp must be rejected")
	}
}

func TestGenerateAPIKeyUsesMoxiaPrefixWithUnchangedEntropy(t *testing.T) {
	seen := make(map[string]bool, 8)
	for i := 0; i < 8; i++ {
		key := GenerateAPIKey()
		if key == "" {
			t.Fatal("GenerateAPIKey returned empty string")
		}
		if !strings.HasPrefix(key, "sk-moxia-") {
			t.Fatalf("new keys must use sk-moxia-, got %q", key)
		}
		if strings.HasPrefix(key, legacyPrefixLiteral) {
			t.Fatalf("new keys must never use the legacy prefix, got %q", key)
		}
		body := strings.TrimPrefix(key, APIKeySecretPrefix)
		// Entropy is unchanged on purpose: same 48-character alphabet as before the
		// rename, only the prefix moved.
		if len(body) != 48 {
			t.Fatalf("key body: got %d chars want 48 (%q)", len(body), key)
		}
		for _, r := range body {
			ok := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
			if !ok {
				t.Fatalf("key body has a character outside the fixed alphabet: %q", key)
			}
		}
		if seen[key] {
			t.Fatalf("duplicate key generated: %q", key)
		}
		seen[key] = true
	}
}

// legacyPrefixLiteral 是改名前的旧前缀。生产代码里已经没有这个常量了（Route B 把
// sk-octopus- 整条鉴权分支连根拔掉，连常量都不留），所以这里写死字面量：它存在的唯一
// 目的就是让「新签 Key 绝不用旧前缀」这条断言还能咬住人。
const legacyPrefixLiteral = "sk-octopus-"

func TestAPIKeyPrefixIsMoxiaOnly(t *testing.T) {
	if !strings.HasPrefix(APIKeySecretPrefix, "sk-moxia-") {
		t.Fatalf("the one accepted prefix must be sk-moxia-, got %q", APIKeySecretPrefix)
	}
	if strings.HasPrefix(APIKeySecretPrefix, legacyPrefixLiteral) {
		t.Fatalf("the accepted prefix must not be the legacy one: %q", APIKeySecretPrefix)
	}
}
