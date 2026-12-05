package relay

import (
	"testing"

	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 本文件是 Route B「纯血 Moxia」的**逐字节金值**：claude / codex / route 三类盐值各一组
// 期望字符串。每一个金值都是**外部独立算出**再抄进来的——python 的
// uuid.uuid5(NAMESPACE_OID, ...) 与 hashlib.sha256(...)，命名空间
// 6ba7b812-9dad-11d1-80b4-00c04fd430c8（RFC-4122 的 OID 空间），不是拿本包实现回算的。
// 所以实现一旦改回旧盐值、旧哈希命名空间或旧的位宽（前 16 字节），这里一定红。
//
// 同时钉住「没有旧输出」：每组都把改名前的旧盐值金值写成 legacy 常量，断言现在的输出
// 与它**不相等**。三类盐都只有一份（没有双盐分支），所以「新输出 != 旧金值」就证明旧
// 哈希再也产不出来；反向（旧金值不会被误认成新金值）由同一组断言覆盖。

const (
	// ---- claude：uuid5(OID, "moxia:claude:session:" + seed) ----
	goldenClaudeSessionAlpha       = "adf6b204-a364-5e0d-9881-5af4c9cf0a96" // seed "client-session-alpha"
	goldenClaudeSessionPromptCache = "c933ac5e-3f15-5bbb-9b5d-6818c0eae40d" // seed "prompt-cache:abc123"
	goldenClaudeSessionKeyFallback = "fc5c5959-d573-5666-8108-95c8bf782fa1" // seed "moxia:7:42"（userID=7, apiKeyID=42）
	// 改名前的旧盐金值：uuid5(OID, "octopus:claude:session:" + seed)，绝不能再出现。
	goldenClaudeLegacySessionAlpha       = "08124a1d-0ac5-58bd-9f38-9da7bc99a0c5"
	goldenClaudeLegacySessionPromptCache = "042a329e-c16f-5665-bc4b-acbd512690c1"
	goldenClaudeLegacySessionKeyFallback = "1d5c51b2-d77b-5c04-8b4d-06842ed77488" // 旧 seed "octopus:7:42"

	// ---- codex：uuid5(OID, "moxia:codex:" + kind + ":" + seed) ----
	goldenCodexSessionSeed       = "941f31b8-c5f9-5319-be46-d062d0c02339" // "session" / "user=7|api_key=42|model=gpt-5.5"
	goldenCodexAutoPromptCache   = "f274879c-95e5-588c-90c3-a24fbe72b3ae" // "auto-prompt-cache" / "auto-prompt-cache:7f3a"
	goldenCodexClientSessionSeed = "8a3dbfe7-234c-56ad-a8f9-3e0a029d08fc" // "session" / "user=7|api_key=42|model=gpt-5.5|client_session=alpha"
	// 改名前的旧盐金值：uuid5(OID, "octopus:codex:" + kind + ":" + seed)。
	goldenCodexLegacySessionSeed     = "fb5bac0a-5d3d-5bb7-b342-332d5fc68e16"
	goldenCodexLegacyAutoPromptCache = "0cc45ee2-8ade-568d-badf-deb8718da392"

	// ---- route：sha256(scope + ":" + value) 的前 16 字节，前缀是 scope ----
	goldenRoutePromptAnchorKey = "moxia-request:7a270ba9b89732da133de40647509c50" // "model=gpt-5.5|first_user=kick off the conversation"
	goldenRouteSystemAnchorKey = "moxia-request:8bf5e49c23401c38d65fdd1b2b6ca842" // "model=claude-sonnet-4-5|system=you are helpful|first_user=hello"
	goldenRouteThreadKey       = "moxia-request:7a915fce01061c60b87cfa769d15eca1" // "thread:abc-123"
	// 改名前的旧命名空间金值：octopus-request，绝不能再出现。
	goldenRouteLegacyPromptAnchor = "octopus-request:f353faf3f31f0d30a6bdcaa5a2b4614f"
	goldenRouteLegacySystemAnchor = "octopus-request:78140b989c0ef964126bdd26eeacfd1d"
)

func TestClaudeSessionUUIDGoldenBytes(t *testing.T) {
	cases := []struct {
		name   string
		seed   string
		want   string
		legacy string
	}{
		{"client session key", "client-session-alpha", goldenClaudeSessionAlpha, goldenClaudeLegacySessionAlpha},
		{"prompt cache key", "prompt-cache:abc123", goldenClaudeSessionPromptCache, goldenClaudeLegacySessionPromptCache},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := claudeSessionUUID(tc.seed)
			if got != tc.want {
				t.Fatalf("claudeSessionUUID(%q) = %q, want the precomputed moxia golden %q", tc.seed, got, tc.want)
			}
			if got == tc.legacy {
				t.Fatalf("claudeSessionUUID(%q) reproduced the retired octopus:claude:session salt: %q", tc.seed, got)
			}
		})
	}
}

// TestClaudeFingerprintSessionIDFallbackGoldenBytes 钉住「匿名但有身份」的兜底 seed：
// userID/apiKeyID 拼出的 seed 是 moxia:<user>:<key>，不是旧的 octopus:<user>:<key>。
func TestClaudeFingerprintSessionIDFallbackGoldenBytes(t *testing.T) {
	ra := &relayAttempt{relayRequest: &relayRequest{userID: 7, apiKeyID: 42}}
	got := ra.claudeFingerprintSessionID()
	if got != goldenClaudeSessionKeyFallback {
		t.Fatalf("fallback session id = %q, want the precomputed moxia golden %q", got, goldenClaudeSessionKeyFallback)
	}
	if got == goldenClaudeLegacySessionKeyFallback {
		t.Fatalf("fallback session id reproduced the retired octopus:<user>:<key> seed: %q", got)
	}
}

func TestStableCodexUUIDGoldenBytes(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		seed   string
		want   string
		legacy string
	}{
		{"default session", "session", "user=7|api_key=42|model=gpt-5.5", goldenCodexSessionSeed, goldenCodexLegacySessionSeed},
		{"auto prompt cache", "auto-prompt-cache", "auto-prompt-cache:7f3a", goldenCodexAutoPromptCache, goldenCodexLegacyAutoPromptCache},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stableCodexUUID(tc.kind, tc.seed)
			if got != tc.want {
				t.Fatalf("stableCodexUUID(%q, %q) = %q, want the precomputed moxia golden %q", tc.kind, tc.seed, got, tc.want)
			}
			if got == tc.legacy {
				t.Fatalf("stableCodexUUID(%q, %q) reproduced the retired octopus:codex salt: %q", tc.kind, tc.seed, got)
			}
		})
	}
}

// TestDefaultCodexSessionIDGoldenBytes 走真实 seed 拼装（user/api_key/model/client_session
// 四段），证明生产路径与上面的盐值金值是同一串字节。
func TestDefaultCodexSessionIDGoldenBytes(t *testing.T) {
	ra := &relayAttempt{relayRequest: &relayRequest{
		userID:           7,
		apiKeyID:         42,
		requestModel:     "GPT-5.5",
		clientSessionKey: "alpha",
	}}
	got := ra.defaultCodexSessionID()
	if got != goldenCodexClientSessionSeed {
		t.Fatalf("default codex session id = %q, want the precomputed moxia golden %q", got, goldenCodexClientSessionSeed)
	}
	ra2 := &relayAttempt{relayRequest: &relayRequest{
		userID: 7, apiKeyID: 42, requestModel: "GPT-5.5",
	}}
	wantNoSession := stableCodexUUID("session", "user=7|api_key=42|model=gpt-5.5|request=null")
	if got2 := ra2.defaultCodexSessionID(); got2 != wantNoSession {
		t.Fatalf("session-key-less seed = %q, want %q", got2, wantNoSession)
	}
}

func TestRouteSessionKeyGoldenBytes(t *testing.T) {
	cases := []struct {
		name string
		seed string
		want string
	}{
		{"prompt anchor", "model=gpt-5.5|first_user=kick off the conversation", goldenRoutePromptAnchorKey},
		{"system + first user anchor", "model=claude-sonnet-4-5|system=you are helpful|first_user=hello", goldenRouteSystemAnchorKey},
		{"thread header", "thread:abc-123", goldenRouteThreadKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hashRouteSessionKey(routeSessionKeyHashScope, tc.seed)
			if got != tc.want {
				t.Fatalf("hashRouteSessionKey(%q, %q) = %q, want the precomputed moxia golden %q", routeSessionKeyHashScope, tc.seed, got, tc.want)
			}
			if routeSessionKeyHashScope != "moxia-request" {
				t.Fatalf("hash namespace = %q, want moxia-request (no second namespace)", routeSessionKeyHashScope)
			}
			if got == goldenRouteLegacyPromptAnchor || got == goldenRouteLegacySystemAnchor {
				t.Fatalf("route key reproduced a retired octopus-request golden: %q", got)
			}
		})
	}
}

// TestPromptAnchorKeysMatchGoldenBytes 交付路径必须与上表的金值逐字节一致：托管路径
// （deriveMoxiaManagedPromptAnchorSessionInfo）与 raw 透传路径
// （deriveRawProtocolPromptAnchorSessionInfo）各走一遍，且都不产出旧命名空间的键。
func TestPromptAnchorKeysMatchGoldenBytes(t *testing.T) {
	managed := deriveMoxiaManagedClientSessionInfo(&transformermodel.InternalLLMRequest{
		Model: "gpt-5.5",
		Messages: []transformermodel.Message{
			{Role: "user", Content: textMessageContent("kick off the conversation")},
		},
	})
	if managed.Key != goldenRoutePromptAnchorKey {
		t.Fatalf("managed prompt anchor = %q, want %q", managed.Key, goldenRoutePromptAnchorKey)
	}
	if managed.Key == goldenRouteLegacyPromptAnchor {
		t.Fatalf("managed prompt anchor reproduced the retired octopus-request golden: %q", managed.Key)
	}

	raw := deriveRawProtocolClientSessionInfo(map[string]any{"model": "gpt-5.5", "input": "kick off the conversation"})
	if raw.Key != goldenRoutePromptAnchorKey {
		t.Fatalf("raw prompt anchor = %q, want %q", raw.Key, goldenRoutePromptAnchorKey)
	}
	if raw.Key == goldenRouteLegacyPromptAnchor {
		t.Fatalf("raw prompt anchor reproduced the retired octopus-request golden: %q", raw.Key)
	}

	managedSystem := deriveMoxiaManagedClientSessionInfo(&transformermodel.InternalLLMRequest{
		Model: "claude-sonnet-4-5",
		Messages: []transformermodel.Message{
			{Role: "system", Content: textMessageContent("you are helpful")},
			{Role: "user", Content: textMessageContent("hello")},
		},
	})
	if managedSystem.Key != goldenRouteSystemAnchorKey {
		t.Fatalf("managed system+user anchor = %q, want %q", managedSystem.Key, goldenRouteSystemAnchorKey)
	}
	if managedSystem.Key == goldenRouteLegacySystemAnchor {
		t.Fatalf("managed system+user anchor reproduced the retired octopus-request golden: %q", managedSystem.Key)
	}
}
