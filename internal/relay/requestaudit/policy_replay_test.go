package requestaudit

import (
	"bytes"
	"mime/multipart"
	"strings"
	"testing"
	"time"
)

// policy_replay_test.go —— 同用户同内容重发本地拒绝（next-1130 第 2 件）的指纹与表语义。
//
// 这里只钉两件纯逻辑：指纹必须是**完整有序内容**（不是 24KB 审查取样），表必须是
// 「首次拒绝起算 10 分钟、命中不续期、按代 ID 解除」。端到端计数在 relay 包
// （internal/relay/policy_replay_test.go），管理员解除的验收在 handlers 包。

func mustDigest(t *testing.T, contentType, body string) [32]byte {
	t.Helper()
	digest, ok := PolicyReplayDigest(contentType, []byte(body))
	if !ok {
		t.Fatalf("expected a digest for %q", body)
	}
	return digest
}

// TestPolicyReplayDigestExactOrderedContent 钉「什么算同一份内容」。
func TestPolicyReplayDigestExactOrderedContent(t *testing.T) {
	const contentType = "application/json"

	t.Run("JSON key order is normalised", func(t *testing.T) {
		a := mustDigest(t, contentType, `{"model":"m","messages":[{"role":"user","content":"hello"}]}`)
		b := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"hello"}],"model":"m"}`)
		if a != b {
			t.Fatal("JSON 对象键序不同但内容相同：必须命中同一指纹")
		}
	})

	t.Run("stream switch and request id are ignored", func(t *testing.T) {
		a := mustDigest(t, contentType, `{"model":"m","messages":[{"role":"user","content":"hello"}]}`)
		b := mustDigest(t, contentType,
			`{"model":"other-model","stream":true,"stream_options":{"include_usage":true},"request_id":"req-2","messages":[{"role":"user","content":"hello"}]}`)
		if a != b {
			t.Fatal("流式开关/请求 ID/选路参数不参与指纹：同内容换这些参数必须命中")
		}
	})

	t.Run("array order matters", func(t *testing.T) {
		a := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`)
		b := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"b"},{"role":"user","content":"a"}]}`)
		if a == b {
			t.Fatal("消息顺序变了就是不同内容：顺序必须参与指纹")
		}
	})

	t.Run("same prefix but different full content", func(t *testing.T) {
		prefix := strings.Repeat("A", 24<<10)
		a := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"`+prefix+`-first"}]}`)
		b := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"`+prefix+`-second"}]}`)
		if a == b {
			t.Fatal("24 KB 之外有差异也必须判成不同内容：禁止用审查取样当拒绝指纹")
		}
	})

	t.Run("tool declarations and results matter", func(t *testing.T) {
		base := `{"messages":[{"role":"user","content":"run it"}],"tools":[{"type":"function","function":{"name":"shell","parameters":{"type":"object"}}}]`
		a := mustDigest(t, contentType, base+`}`)
		b := mustDigest(t, contentType, base+`,"tool_choice":"none"}`)
		if a == b {
			t.Fatal("工具声明变化必须判成不同内容")
		}
		c := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"run it"},{"role":"tool","content":"exit 0"}]}`)
		d := mustDigest(t, contentType, `{"messages":[{"role":"user","content":"run it"},{"role":"tool","content":"exit 1"}]}`)
		if c == d {
			t.Fatal("工具结果变化必须判成不同内容")
		}
	})

	t.Run("image bytes matter", func(t *testing.T) {
		a := mustDigest(t, contentType, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`)
		b := mustDigest(t, contentType, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAB"}}]}]}`)
		if a == b {
			t.Fatal("图片字节变化必须判成不同内容")
		}
	})

	t.Run("numbers do not go through float64", func(t *testing.T) {
		a := mustDigest(t, contentType, `{"input":"x","seed":10000000000000000000001}`)
		b := mustDigest(t, contentType, `{"input":"x","seed":10000000000000000000002}`)
		if a == b {
			t.Fatal("两个只在小数位之外不同的整数不能因为 float64 舍入撞成同一指纹")
		}
	})
}

// TestPolicyReplayDigestMultipart 钉 multipart 口径：哈希字段名 + 文件字节，
// 文件名/part 头不进指纹（换个文件名还是同一份内容）。
func TestPolicyReplayDigestMultipart(t *testing.T) {
	build := func(t *testing.T, filename, image []byte, prompt, model string) (string, []byte) {
		t.Helper()
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		if err := writer.WriteField("model", model); err != nil {
			t.Fatalf("write model field: %v", err)
		}
		part, err := writer.CreateFormFile("image", string(filename))
		if err != nil {
			t.Fatalf("create image part: %v", err)
		}
		if _, err := part.Write(image); err != nil {
			t.Fatalf("write image bytes: %v", err)
		}
		if err := writer.WriteField("prompt", prompt); err != nil {
			t.Fatalf("write prompt field: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("close multipart writer: %v", err)
		}
		return writer.FormDataContentType(), buf.Bytes()
	}

	contentTypeA, bodyA := build(t, []byte("cat.png"), []byte("PNGDATA"), "a cat", "model-a")
	contentTypeB, bodyB := build(t, []byte("renamed.png"), []byte("PNGDATA"), "a cat", "model-b")
	contentTypeC, bodyC := build(t, []byte("cat.png"), []byte("PNGDATB"), "a cat", "model-a")

	digestA, ok := PolicyReplayDigest(contentTypeA, bodyA)
	if !ok {
		t.Fatal("multipart body must produce a digest")
	}
	digestB, ok := PolicyReplayDigestReader(contentTypeB, bytes.NewReader(bodyB))
	if !ok {
		t.Fatal("multipart body must produce a digest")
	}
	if digestA != digestB {
		t.Fatal("changing only the filename and routing model must not change the digest")
	}
	digestC, ok := PolicyReplayDigest(contentTypeC, bodyC)
	if !ok {
		t.Fatal("multipart body must produce a digest")
	}
	if digestA == digestC {
		t.Fatal("图片字节变了必须判成不同内容")
	}
}

// TestPolicyReplayDigestUnparsable 钉「拿不到完整内容就不出指纹」：
// 声明 JSON 却解析不了、空正文、空 multipart 都必须返回 false（调用方沿原路径）。
func TestPolicyReplayDigestUnparsable(t *testing.T) {
	if _, ok := PolicyReplayDigest("application/json", nil); ok {
		t.Fatal("空正文不能出指纹")
	}
	if _, ok := PolicyReplayDigest("application/json", []byte(`{"messages":[`)); ok {
		t.Fatal("解析不了的 JSON 不能出指纹（不许写短截指纹）")
	}
	if _, ok := PolicyReplayDigest("application/json", []byte(`{"a":1} {"b":2}`)); ok {
		t.Fatal("多段 JSON 不猜：按解析不了处理")
	}
	if _, ok := PolicyReplayDigest("multipart/form-data; boundary=nope", []byte("not multipart")); ok {
		t.Fatal("读不出 part 的 multipart 不能出指纹")
	}
}

// TestPolicyReplayStoreWindow 钉表的期限口径：首次拒绝起算、9m59s 仍命中、10m 到期、
// 重发/并行的同类拒绝都不续期。
func TestPolicyReplayStoreWindow(t *testing.T) {
	store := NewPolicyReplayStore()
	base := time.Date(2026, 11, 30, 16, 15, 0, 123456789, time.UTC)
	now := base
	store.SetClock(func() time.Time { return now })

	userID := 42
	digest := mustDigest(t, "application/json", `{"messages":[{"role":"user","content":"refused"}]}`)

	entry, created := store.Mark(userID, digest, "cyber_policy", 7, 400)
	if !created {
		t.Fatal("首次拒绝必须新建一代")
	}
	if !entry.ExpiresAt.Equal(base.Add(PolicyReplayTTL)) {
		t.Fatalf("expiry = %v, want first refusal + %v", entry.ExpiresAt, PolicyReplayTTL)
	}

	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("刚写入的一代必须命中")
	}

	// 9m59s：仍命中，且时间推进不会续期。
	now = base.Add(9*time.Minute + 59*time.Second)
	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("9m59s 必须仍然命中")
	}
	if again, ok := store.Mark(userID, digest, "cyber_policy", 7, 400); ok {
		t.Fatal("命中期内再记一次不能新建代")
	} else if !again.ExpiresAt.Equal(entry.ExpiresAt) {
		t.Fatalf("重发把失效时间改掉了：%v -> %v", entry.ExpiresAt, again.ExpiresAt)
	}
	if again, hit := store.Lookup(userID, digest); !hit || !again.ExpiresAt.Equal(entry.ExpiresAt) {
		t.Fatal("本地命中不能续期")
	}

	// 另一把 Key 共用同一条（键只有用户 + 内容）。
	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("同用户的另一个 Key 必须命中同一条")
	}
	// 别的用户不命中。
	if _, hit := store.Lookup(userID+1, digest); hit {
		t.Fatal("别的用户不能被同一份内容连坐")
	}

	now = base.Add(PolicyReplayTTL - time.Nanosecond)
	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("block must still be active one nanosecond before expiry")
	}
	// 10m 整：到期，下一次真实上游判定照常发生。
	now = base.Add(PolicyReplayTTL)
	if _, hit := store.Lookup(userID, digest); hit {
		t.Fatal("10m 到期后必须放行给上游判")
	}
	if store.Len() != 0 {
		t.Fatalf("过期项必须被清掉，剩 %d 条", store.Len())
	}
	if entry2, created := store.Mark(userID, digest, "cyber_policy", 7, 400); !created {
		t.Fatal("到期后再被拒绝必须能新建一代")
	} else if entry2.BlockID == entry.BlockID {
		t.Fatal("新的一代必须是新的代 ID")
	}
}

func TestPolicyReplayStoreDeferredObservation(t *testing.T) {
	store := NewPolicyReplayStore()
	first := time.Date(2026, 11, 30, 16, 15, 0, 123, time.UTC)
	now := first.Add(45 * time.Second)
	store.SetClock(func() time.Time { return now })
	digest := mustDigest(t, "application/json", `{"input":"a postcard"}`)
	entry, created := store.MarkAt(1, digest, "content_policy", 1, 400, first)
	if !created || !entry.FirstSeen.Equal(first) || !entry.ExpiresAt.Equal(first.Add(PolicyReplayTTL)) {
		t.Fatalf("deferred attribution reset the refusal clock: %+v", entry)
	}
	now = first.Add(PolicyReplayTTL)
	if _, created := store.MarkAt(1, digest, "content_policy", 1, 400, first); created {
		t.Fatal("an expired observation must never create a new block")
	}
}

func TestPolicyReplayStoreCapacity(t *testing.T) {
	t.Setenv("OCTOPUS_POLICY_REPLAY_MAX_ENTRIES", "invalid")
	if cap := NewPolicyReplayStore().maxEntries; cap != 65536 {
		t.Fatalf("default capacity = %d, want 65536", cap)
	}
	t.Setenv("OCTOPUS_POLICY_REPLAY_MAX_ENTRIES", "2")
	store := NewPolicyReplayStore()
	base := time.Date(2026, 11, 30, 16, 15, 0, 123, time.UTC)
	now := base
	store.SetClock(func() time.Time { return now })
	mark := func(key byte) PolicyReplayEntry {
		t.Helper()
		entry, created := store.Mark(1, [32]byte{key}, "content_policy", 1, 400)
		if !created {
			t.Fatalf("key %d: expected a new entry", key)
		}
		return entry
	}

	expired := mark(1)
	now = base.Add(time.Minute)
	oldestActive := mark(2)
	now = base.Add(PolicyReplayTTL)
	mark(3)
	if n, count := store.Len(), store.CapacityEvictions(); n != 2 || count != 0 {
		t.Fatalf("after expiry: size=%d forced evictions=%d, want (2,0)", n, count)
	}
	if _, hit := store.Lookup(1, expired.Digest); hit {
		t.Fatal("expired entry is still present")
	}
	if _, hit := store.Lookup(1, oldestActive.Digest); !hit {
		t.Fatal("an active entry was evicted despite an expired slot")
	}

	now = now.Add(time.Nanosecond)
	mark(4)
	if n, count := store.Len(), store.CapacityEvictions(); n != 2 || count != 1 {
		t.Fatalf("after forced eviction: size=%d forced evictions=%d, want (2,1)", n, count)
	}
	if _, hit := store.Lookup(1, oldestActive.Digest); hit {
		t.Fatal("oldest active entry was not evicted")
	}
	if _, released := store.Release(oldestActive.BlockID); released {
		t.Fatal("forced eviction left the administrator index live")
	}
	for _, key := range []byte{3, 4} {
		if _, hit := store.Lookup(1, [32]byte{key}); !hit {
			t.Errorf("newer entry %d was unexpectedly evicted", key)
		}
	}
}

// TestPolicyReplayStoreRelease 钉管理员解除：按代 ID、幂等、旧代 ID 解不掉新一代。
func TestPolicyReplayStoreRelease(t *testing.T) {
	store := NewPolicyReplayStore()
	base := time.Date(2026, 11, 30, 16, 15, 0, 0, time.UTC)
	now := base
	store.SetClock(func() time.Time { return now })

	userID := 7
	digest := mustDigest(t, "application/json", `{"messages":[{"role":"user","content":"refused"}]}`)
	first, created := store.Mark(userID, digest, "cyber_policy", 3, 400)
	if !created {
		t.Fatal("首次拒绝必须新建一代")
	}
	if _, released := store.Release(first.BlockID); !released {
		t.Fatal("管理员必须能解掉当前这一代")
	}
	if _, released := store.Release(first.BlockID); released {
		t.Fatal("重复解除必须幂等（false），不能报错也不能再解一次")
	}
	if _, hit := store.Lookup(userID, digest); hit {
		t.Fatal("解除后同样的内容必须能再让上游判一次")
	}

	// 解除后上游又拒了一次：新一代要拦住，旧代 ID 不能把它解掉。
	second, created := store.Mark(userID, digest, "cyber_policy", 3, 400)
	if !created {
		t.Fatal("解除后再被拒绝必须能新建一代")
	}
	if second.BlockID == first.BlockID {
		t.Fatal("新一代必须有新的代 ID")
	}
	if _, released := store.Release(first.BlockID); released {
		t.Fatal("旧代 ID 不能删掉同指纹的新一代")
	}
	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("旧代 ID 的解除请求不能放行新一代")
	}
	if _, released := store.Release(second.BlockID); !released {
		t.Fatal("新一代必须能按自己的代 ID 解除")
	}

	// 进程内清空：Reset 之后一条都不剩。
	store.Mark(userID, digest, "cyber_policy", 3, 400)
	store.Reset()
	if store.Len() != 0 {
		t.Fatal("Reset 必须清空进程内整张表")
	}
	if _, hit := store.Lookup(userID, digest); hit {
		t.Fatal("Reset 之后不能还有命中")
	}
}

// TestPolicyReplayStoreParallelFirstWriteWins 钉「并行的同类拒绝均不延 TTL」：
// 同指纹并发 Mark 只有一个建成，所有返回值指向同一代、同一失效时间。
func TestPolicyReplayStoreParallelFirstWriteWins(t *testing.T) {
	store := NewPolicyReplayStore()
	base := time.Date(2026, 11, 30, 16, 15, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return base })
	digest := mustDigest(t, "application/json", `{"messages":[{"role":"user","content":"refused"}]}`)

	const workers = 16
	type outcome struct {
		entry   PolicyReplayEntry
		created bool
	}
	results := make(chan outcome, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			entry, created := store.Mark(11, digest, "cyber_policy", 5, 400)
			results <- outcome{entry: entry, created: created}
		}()
	}
	close(start)

	created := 0
	var blockID string
	for i := 0; i < workers; i++ {
		got := <-results
		if got.created {
			created++
			blockID = got.entry.BlockID
		}
		if got.entry.ExpiresAt != base.Add(PolicyReplayTTL) {
			t.Fatalf("并发 Mark 出现了不同失效时间：%v", got.entry.ExpiresAt)
		}
	}
	if created != 1 {
		t.Fatalf("同指纹并发只能新建一代，实际 %d 代", created)
	}
	if store.Len() != 1 {
		t.Fatalf("表里只应有一代，实际 %d", store.Len())
	}
	if blockID == "" {
		t.Fatal("新建的一代必须有代 ID")
	}
}

// TestPolicyReplayTentativeGenerationGuard 钉 SWE-2 19:25 的代 ID 幂等口径：
// 前波晚结算携带的旧代 BlockID 不能撤销/转正后波新建的暂定项。
func TestPolicyReplayTentativeGenerationGuard(t *testing.T) {
	store := NewPolicyReplayStore()
	base := time.Date(2026, 11, 30, 17, 0, 0, 0, time.UTC)
	now := base
	store.SetClock(func() time.Time { return now })

	userID := 7
	digest := mustDigest(t, "application/json", `{"messages":[{"role":"user","content":"refused"}]}`)

	// 前波新建 gen1，随后被管理员解除，后波新建 gen2（同指纹）。
	gen1, created := store.MarkTentativeAt(userID, digest, "cyber_policy", 3, 403, base)
	if !created || !gen1.Tentative {
		t.Fatal("前波必须新建一代暂定项")
	}
	if _, released := store.Release(gen1.BlockID); !released {
		t.Fatal("管理员必须能解除 gen1")
	}
	gen2, created := store.MarkTentativeAt(userID, digest, "cyber_policy", 3, 403, base)
	if !created || gen2.BlockID == gen1.BlockID {
		t.Fatal("后波必须新建不同代 ID 的一代")
	}

	// 前波晚结算：带 gen1 的 BlockID 撤销/转正，都不能动 gen2。
	if store.RevokeTentative(userID, digest, gen1.BlockID) {
		t.Fatal("旧代 BlockID 的撤销必须幂等 false，不能误撤后波暂定项")
	}
	if store.ConfirmTentative(userID, digest, gen1.BlockID) {
		t.Fatal("旧代 BlockID 的转正必须幂等 false，不能误转正后波暂定项")
	}
	entry, hit := store.Lookup(userID, digest)
	if !hit || !entry.Tentative || entry.BlockID != gen2.BlockID {
		t.Fatalf("gen2 必须原样存活: hit=%v entry=%+v", hit, entry)
	}

	// 后波自己的结算：带 gen2 的 BlockID 才生效。
	if !store.ConfirmTentative(userID, digest, gen2.BlockID) {
		t.Fatal("本波 BlockID 必须能转正自己的暂定项")
	}
	if entry, _ := store.Lookup(userID, digest); entry.Tentative {
		t.Fatal("转正后 Tentative 必须清零")
	}
	// 已转正后即使 BlockID 对也不能再撤销（赢家迟到的撤销不动正式项）。
	if store.RevokeTentative(userID, digest, gen2.BlockID) {
		t.Fatal("已转正的条目不能再被撤销")
	}
	if _, hit := store.Lookup(userID, digest); !hit {
		t.Fatal("正式项必须继续拦截")
	}
}
