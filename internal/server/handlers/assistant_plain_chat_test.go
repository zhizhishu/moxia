package handlers

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
)

func TestAssistantPlainChatTermsAreNotSecrets(t *testing.T) {
	e := setupUserAdminEnv(t)
	calls := 0
	stubAssistant(t, nil, nil, func(_ context.Context, _ int, _ string, _ string, turns []assistant.Turn) (assistant.Completion, error) {
		calls++
		return assistant.Completion{Reply: "Token 是一种凭据，也可能指文本单位。"}, nil
	})
	ask := func(content string, status int) {
		t.Helper()
		body := gin.H{"scope": "none", "channel_id": 1, "model": "fixture", "messages": []gin.H{{"role": "user", "content": "Token 是什么？"}, {"role": "assistant", "content": "Token 是模型处理文本使用的单位。"}, {"role": "user", "content": content}}, "earlier": []string{"密码是怎么验证的？"}}
		res, _ := e.do(t, "POST", "/api/v1/assistant/chat", e.token, body)
		if res.Code != status {
			t.Fatalf("got %d want %d", res.Code, status)
		}
	}
	for _, q := range []string{"请解释 Cookie 为什么失效", "密码是怎么验证的？", "Token 是什么？", "我希望先解释 API Key 是什么"} {
		ask(q, 200)
		if rec, _ := e.do(t, "POST", "/api/v1/assistant/memories", e.token, gin.H{"scope": "personal", "text": q}); rec.Code != 200 {
			t.Fatalf("preference: %d", rec.Code)
		}
	}
	for _, secret := range []string{"密码是示例内容", "Token 为 not-a-real-key", "Authorization: Bearer example-test-only", "Token 是什么？密码是示例内容", "密钥：测试值"} {
		ask(secret, 400)
	}
	if calls != 4 {
		t.Fatal("credential data passed to chat")
	}
}
