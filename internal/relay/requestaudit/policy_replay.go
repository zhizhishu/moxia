package requestaudit

// policy_replay.go — 「同用户同内容重发本地拒绝」的指纹与短期表（next-1130 第 2 件）。
//
// 口径（用户 2026-11-30 16:15 拍板，逐字）：
//   - 键 = 用户 × 完整有序内容 SHA-256（版本标识 + 长度前缀）；
//   - 期限 10 分钟，从**首次明确拒绝**起算；本地命中不续期；
//   - 进程内带过期的存储，只留 Lookup / Mark / Release 三个边界，本包不造接口层、
//     不接 Redis（后续多副本要共享就在这三个调用点换实现）。
//
// 参照 sub2api backend/internal/service/openai_cyber_session_block.go:89-129 的
// 「会话范围内拦住同一份 cyber 内容」与本仓
// backend/internal/service/content_moderation_hash_cache.go:11-43 的哈希缓存形状；
// 那边的范围是会话 + 历史前缀，这里按已决策的**完整内容精确匹配**：前缀相同不算、
// 顺序变了不算、24 KB 之外有差异就算不同内容。
//
// 本文件只放指纹与短期表：判定「这次失败是不是结构化上游政策拒绝」在 errorjudge，
// 读写时机与落库在 relay（见 relay/policy_replay_hook.go）。

import (
	"bufio"
	"bytes"
	"container/heap"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"mime"
	"mime/multipart"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/octopus/internal/utils/log"
)

// PolicyReplayTTL 是一条拦截的存活时长：首次明确拒绝起算 10 分钟，本地命中不续期。
const PolicyReplayTTL = 10 * time.Minute

// PolicyReplayDigestVersion 是指纹第一段：口径一改就升版本，旧键自然不再命中。
const PolicyReplayDigestVersion = "policy-replay/v2"

// 指纹形状：同一种正文形态才可能互相命中（JSON 的规范化结果和 multipart 的
// 分段摘要本来就不该有交集）。
const (
	policyReplayShapeJSON      = "json"
	policyReplayShapeMultipart = "multipart"
	policyReplayShapeRaw       = "raw"
)

// policyReplayIgnoredFields 是**顶层**不参与指纹的字段：流式开关、请求 ID、凭据、
// 选路参数，以及客户端附带的纯标识信息（不是用户内容）。
//
// 只在顶层过滤：消息体里的同名字段（例如 tool result 里的 id）仍是内容的一部分。
// 不在这里列的字段一律参与哈希——多算只会让指纹更精确（少命中，等于沿用原路径），
// 少算才会把不同内容判成同一份。
var policyReplayIgnoredFields = map[string]struct{}{
	// 流式开关：同一份内容流式/非流式是同一次提交。
	"stream":         {},
	"stream_options": {},
	// 选路参数（模型名、分组、渠道、优先级等）：决定发给谁，不决定内容。
	"model":      {},
	"channel":    {},
	"channelid":  {},
	"channel_id": {},
	"group":      {},
	"provider":   {},
	"route":      {},
	"routing":    {},
	"priority":   {},
	"weight":     {},
	"endpoint":   {},
	// 请求 ID / 幂等键。
	"request_id":        {},
	"requestid":         {},
	"client_request_id": {},
	"idempotency_key":   {},
	"trace_id":          {},
	// 凭据（正常不会出现在正文里，出现也不进指纹）。
	"api_key":       {},
	"apikey":        {},
	"key":           {},
	"authorization": {},
	"token":         {},
	"access_token":  {},
	"credentials":   {},
	// 客户端附带的纯标识：改了不代表内容变了。
	"metadata":            {},
	"user":                {},
	"prompt_cache_key":    {},
	"safety_identifier":   {},
	"trace":               {},
	"span":                {},
	"logprobs":            {},
	"top_logprobs":        {},
	"service_tier":        {},
	"store":               {},
	"parallel_tool_calls": {},
}

// PolicyReplayDigest 计算一次请求「完整有序内容」的 SHA-256 摘要。
//
// 取的是发起请求时的完整内容：角色与 messages/input/contents、instructions/system、
// 工具声明与工具结果、有内容意义的上下文引用（如 previous_response_id）、完整有序的
// 图片/音频/附件摘要。数组顺序原样保留，JSON 对象键序规范化，数字按原文（不经
// float64，1.0 与 1 不会被抹成同一个值）。
//
// 返回 false = 拿不到完整内容（空正文、声明 JSON 却解析不了、multipart 读不出 parts…）：
// 调用方必须沿用原路径，**不写短截指纹**——宁可不拦，也不能用半份内容判同一份内容。
func PolicyReplayDigest(contentType string, body []byte) ([32]byte, bool) {
	return PolicyReplayDigestReader(contentType, bytes.NewReader(body))
}

// PolicyReplayDigestReader hashes directly from a body reader. Binary bodies and
// multipart parts are streamed; JSON retains only a token at a time and the
// key/digest pairs needed to sort each open object, not a second canonical body.
func PolicyReplayDigestReader(contentType string, body io.Reader) ([32]byte, bool) {
	var zero [32]byte
	mediaType, params, mimeErr := mime.ParseMediaType(strings.TrimSpace(contentType))
	if mimeErr == nil && mediaType == "multipart/form-data" {
		return policyReplayMultipartDigest(params["boundary"], body)
	}
	reader := bufio.NewReader(body)
	prefix := sha256.New()
	var whitespace int64
	for {
		next, err := reader.Peek(1)
		if err != nil && err != io.EOF {
			return zero, false
		}
		if len(next) == 0 || !strings.ContainsRune(" \t\r\n", rune(next[0])) {
			if len(next) > 0 && (next[0] == '{' || next[0] == '[') {
				return policyReplayJSONDigest(reader)
			}
			break
		}
		_, _ = prefix.Write(next)
		_, _ = reader.Discard(1)
		whitespace++
	}
	if mimeErr == nil && mediaType == "application/json" {
		return zero, false
	}
	n, err := io.Copy(prefix, reader)
	if err != nil || n+whitespace == 0 {
		return zero, false
	}
	w := newPolicyReplayHasher(policyReplayShapeRaw)
	w.writePart(prefix.Sum(nil))
	return w.sum(), true
}

func policyReplayJSONDigest(reader io.Reader) ([32]byte, bool) {
	var zero [32]byte
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	root, err := policyReplayJSONValue(decoder, 0, true)
	if err != nil {
		return zero, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return zero, false
	}
	w := newPolicyReplayHasher(policyReplayShapeJSON)
	w.writePart(root[:])
	return w.sum(), true
}

// policyReplayMultipartDigest 按 part 出现顺序哈希「字段名 + 该 part 内容的摘要」。
//
// 文件名、part 头（Content-Type 等）不进哈希；字段排除规则与 JSON 顶层相同。
// 内容字节变了才算变了内容。读不出 part 流就不出指纹。
func policyReplayMultipartDigest(boundary string, body io.Reader) ([32]byte, bool) {
	var zero [32]byte
	if strings.TrimSpace(boundary) == "" {
		return zero, false
	}
	reader := multipart.NewReader(body, boundary)
	w := newPolicyReplayHasher(policyReplayShapeMultipart)
	parts := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return zero, false
		}
		name := part.FormName()
		if policyReplayIgnoresField(name) {
			if _, err := io.Copy(io.Discard, part); err != nil {
				return zero, false
			}
			continue
		}
		w.writePart([]byte(name))
		if err := w.writeStream(part); err != nil {
			_ = part.Close()
			return zero, false
		}
		_ = part.Close()
		parts++
	}
	if parts == 0 {
		return zero, false
	}
	return w.sum(), true
}

// policyReplayJSONValue hashes tagged values and sorts only object members.
// Repeated object keys use the last value, like decoding into map[string]any.
func policyReplayJSONValue(decoder *json.Decoder, depth int, keep bool) ([32]byte, error) {
	var zero [32]byte
	if depth > 10000 {
		return zero, fmt.Errorf("policy replay JSON exceeds maximum depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return zero, err
	}
	var w *policyReplayHasher
	if keep {
		w = &policyReplayHasher{h: sha256.New()}
	}
	switch v := token.(type) {
	case json.Delim:
		switch v {
		case '{':
			var members map[string][32]byte
			if keep {
				w.writePart([]byte("object"))
				members = make(map[string][32]byte)
			}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return zero, err
				}
				name := key.(string) // Decoder.Token returned a valid object key.
				include := keep && (depth != 0 || !policyReplayIgnoresField(name))
				digest, err := policyReplayJSONValue(decoder, depth+1, include)
				if err != nil {
					return zero, err
				}
				if include {
					members[name] = digest
				}
			}
			if keep {
				keys := make([]string, 0, len(members))
				for key := range members {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					w.writePart([]byte(key))
					digest := members[key]
					w.writePart(digest[:])
				}
			}
		case '[':
			if keep {
				w.writePart([]byte("array"))
			}
			for decoder.More() {
				digest, err := policyReplayJSONValue(decoder, depth+1, keep)
				if err != nil {
					return zero, err
				}
				if keep {
					w.writePart(digest[:])
				}
			}
		default:
			return zero, fmt.Errorf("unexpected JSON delimiter %q", v)
		}
		if _, err := decoder.Token(); err != nil {
			return zero, err
		}
	case string:
		if keep {
			w.writePart([]byte("string"))
			w.writePart([]byte(v))
		}
	case json.Number:
		if keep {
			w.writePart([]byte("number"))
			w.writePart([]byte(v))
		}
	case bool:
		if keep {
			w.writePart([]byte(strconv.FormatBool(v)))
		}
	case nil:
		if keep {
			w.writePart([]byte("null"))
		}
	}
	if !keep {
		return zero, nil
	}
	return w.sum(), nil
}

func policyReplayIgnoresField(key string) bool {
	_, ignored := policyReplayIgnoredFields[strings.ToLower(strings.TrimSpace(key))]
	return ignored
}

// policyReplayHasher 是 requestaudit.go:248-281 那套「长度前缀 + 分段」写法的复用：
// 每一段先写 uint64 小端长度再写内容，段与段之间不会因为拼接歧义撞到一起。
type policyReplayHasher struct {
	h      hash.Hash
	length [8]byte
}

func newPolicyReplayHasher(shape string) *policyReplayHasher {
	w := &policyReplayHasher{h: sha256.New()}
	w.writePart([]byte(PolicyReplayDigestVersion))
	w.writePart([]byte(shape))
	return w
}

func (w *policyReplayHasher) writePart(part []byte) {
	binary.LittleEndian.PutUint64(w.length[:], uint64(len(part)))
	_, _ = w.h.Write(w.length[:])
	_, _ = w.h.Write(part)
}

// writeStream 把一段流式内容压成固定长度摘要后再做分段写入：multipart 的文件字节
// 不必整体进内存，长度也天然确定。
func (w *policyReplayHasher) writeStream(reader io.Reader) error {
	digest := sha256.New()
	if _, err := io.Copy(digest, reader); err != nil {
		return err
	}
	w.writePart(digest.Sum(nil))
	return nil
}

func (w *policyReplayHasher) sum() [32]byte {
	var out [32]byte
	copy(out[:], w.h.Sum(nil))
	return out
}

// PolicyReplayEntry 是「这个用户的这份内容被上游明确政策拒绝」的一代记录。
type PolicyReplayEntry struct {
	UserID     int       `json:"user_id"`
	APIKeyID   int       `json:"api_key_id"`
	BlockID    string    `json:"policy_block_id"`
	Category   string    `json:"category"`
	StatusCode int       `json:"status_code"`
	FirstSeen  time.Time `json:"first_seen"`
	ExpiresAt  time.Time `json:"expires_at"`
	Digest     [32]byte  `json:"-"`

	// Tentative 竞速暂定项（next-1130-2 round 4）：候选被拒立即生效拦同内容新请求，
	// 但竞速有人成功交付就撤销；全败才转正。撤销只动仍是暂定的项——转正后的不碰。
	Tentative bool `json:"tentative,omitempty"`
}

type policyReplayKey struct {
	userID int
	digest [32]byte
}

const policyReplayDefaultMaxEntries = 65536

// With a fixed TTL the earliest first refusal also expires first. A single
// heap serves both expiration and eviction without scanning the whole table.
type policyReplayNode struct {
	entry PolicyReplayEntry
	seq   uint64
	index int
}

type policyReplayHeap []*policyReplayNode

func (h policyReplayHeap) Len() int { return len(h) }
func (h policyReplayHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.entry.FirstSeen.Equal(b.entry.FirstSeen) {
		return a.seq < b.seq
	}
	return a.entry.FirstSeen.Before(b.entry.FirstSeen)
}
func (h policyReplayHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *policyReplayHeap) Push(item any) {
	node := item.(*policyReplayNode)
	node.index = len(*h)
	*h = append(*h, node)
}
func (h *policyReplayHeap) Pop() any {
	i := len(*h) - 1
	node := (*h)[i]
	(*h)[i] = nil
	*h = (*h)[:i]
	return node
}

// PolicyReplayStore 是进程内的重发拦截表：键 = 用户 ID + 完整内容摘要，
// 值 = 首次时间 / 失效时间 / 拒绝类别 / 记录代 ID。
type PolicyReplayStore struct {
	mu      sync.Mutex
	entries map[policyReplayKey]*policyReplayNode
	// blocks 是代 ID 到键的反查索引：管理员按代 ID 解除用（旧代 ID 解不掉新一代）。
	blocks       map[string]policyReplayKey
	oldest       policyReplayHeap
	maxEntries   int
	capEvictions uint64
	seq          uint64
	prefix       string
	now          func() time.Time
}

// NewPolicyReplayStore uses OCTOPUS_POLICY_REPLAY_MAX_ENTRIES when it is a
// positive integer; otherwise it uses the default limit of 65536.
func NewPolicyReplayStore() *PolicyReplayStore {
	maxEntries, err := strconv.Atoi(strings.TrimSpace(os.Getenv("OCTOPUS_POLICY_REPLAY_MAX_ENTRIES")))
	if err != nil || maxEntries <= 0 {
		maxEntries = policyReplayDefaultMaxEntries
	}
	return &PolicyReplayStore{
		entries:    make(map[policyReplayKey]*policyReplayNode),
		blocks:     make(map[string]policyReplayKey),
		maxEntries: maxEntries,
		prefix:     newPolicyBlockPrefix(),
		now:        time.Now,
	}
}

// PolicyReplay 是进程内唯一的那张表：relay 各入口与管理员解除共用同一个实例。
var PolicyReplay = NewPolicyReplayStore()

// newPolicyBlockPrefix 给进程一个随机前缀：代 ID 只在本进程有效，重启后旧记录里的
// 代 ID 不会撞上新一代（否则一个旧 ID 的解除请求会误伤新拦截）。
func newPolicyBlockPrefix() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "fallback"
	}
	return hex.EncodeToString(buf[:])
}

// clock 读时间源。调用点都在拿表锁之前，所以这里自己加锁（SetClock 可能来自别的
// goroutine）；锁不嵌套。
func (s *PolicyReplayStore) clock() time.Time {
	if s == nil {
		return time.Now()
	}
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	if now == nil {
		return time.Now()
	}
	return now()
}

// SetClock 替换时间源（测试注入假时钟；传 nil 恢复 time.Now）。生产不调用。
func (s *PolicyReplayStore) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now == nil {
		s.now = time.Now
		return
	}
	s.now = now
}

// Reset 清空整张表（进程内边界；测试与运维复位用）。
func (s *PolicyReplayStore) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = make(map[policyReplayKey]*policyReplayNode)
	s.blocks = make(map[string]policyReplayKey)
	s.oldest = nil
}

// Lookup 报告这份内容是否还在拦截期内。过期值在这里被忽略并清除。
func (s *PolicyReplayStore) Lookup(userID int, digest [32]byte) (PolicyReplayEntry, bool) {
	if s == nil || userID <= 0 {
		return PolicyReplayEntry{}, false
	}
	now := s.clock()
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	defer s.mu.Unlock()
	node, ok := s.entries[key]
	if !ok {
		return PolicyReplayEntry{}, false
	}
	if !now.Before(node.entry.ExpiresAt) {
		// 到期即失效：顺手清掉，下一次真实上游判定照常发生。
		s.removeLocked(node)
		return PolicyReplayEntry{}, false
	}
	return node.entry, true
}

// Mark 记下「这个用户的这份内容被上游按结构化政策拒绝了一次」。
//
// 同一指纹只留**第一代**：已有存活的一代就原样返回、不新建代、不续期（本地命中与并行
// 的同类拒绝都不能把 10 分钟往后推）。返回值 created 表示这次真的新建了一代。
// 写入时顺便清理过期项。
func (s *PolicyReplayStore) Mark(userID int, digest [32]byte, category string, apiKeyID, statusCode int) (PolicyReplayEntry, bool) {
	return s.MarkAt(userID, digest, category, apiKeyID, statusCode, time.Time{})
}

// MarkAt preserves the upstream observation time (e.g. a race contender's
// refusal). A delayed observation cannot create an already expired block or
// replace an active generation.
func (s *PolicyReplayStore) MarkAt(userID int, digest [32]byte, category string, apiKeyID, statusCode int, observedAt time.Time) (PolicyReplayEntry, bool) {
	if s == nil || userID <= 0 {
		return PolicyReplayEntry{}, false
	}
	now := s.clock()
	if observedAt.IsZero() {
		observedAt = now
	}
	expiresAt := observedAt.Add(PolicyReplayTTL)
	if !now.Before(expiresAt) {
		return PolicyReplayEntry{}, false
	}
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	s.purgeLocked(now)
	if node, ok := s.entries[key]; ok {
		s.mu.Unlock()
		return node.entry, false
	}
	var evictions uint64
	if len(s.entries) >= s.maxEntries {
		s.removeLocked(s.oldest[0])
		s.capEvictions++
		evictions = s.capEvictions
	}
	s.seq++
	entry := PolicyReplayEntry{
		UserID:     userID,
		APIKeyID:   apiKeyID,
		BlockID:    fmt.Sprintf("%s-%d", s.prefix, s.seq),
		Category:   category,
		StatusCode: statusCode,
		FirstSeen:  observedAt,
		ExpiresAt:  expiresAt,
		Digest:     digest,
	}
	node := &policyReplayNode{entry: entry, seq: s.seq}
	s.entries[key] = node
	s.blocks[entry.BlockID] = key
	heap.Push(&s.oldest, node)
	s.mu.Unlock()
	if evictions != 0 {
		log.Warnf("policy replay: capacity evicted the oldest active entry limit=%d capacity_evictions=%d", s.maxEntries, evictions)
	}
	return entry, true
}

// MarkTentativeAt 记下一条竞速暂定项（round 4）：与 MarkAt 同口径（同指纹只留一代、
// 不续期、到期按首拒+TTL），唯一差别是带 Tentative 标记——竞速赢家成功交付后由
// RevokeTentative 撤销，全败由 ConfirmTentative 转正。Lookup 对暂定项与正式项
// 一视同仁（立即生效拦同内容新请求）。已有存活一代（无论暂定/正式）都原样返回不新建。
func (s *PolicyReplayStore) MarkTentativeAt(userID int, digest [32]byte, category string, apiKeyID, statusCode int, observedAt time.Time) (PolicyReplayEntry, bool) {
	if s == nil || userID <= 0 {
		return PolicyReplayEntry{}, false
	}
	now := s.clock()
	if observedAt.IsZero() {
		observedAt = now
	}
	expiresAt := observedAt.Add(PolicyReplayTTL)
	if !now.Before(expiresAt) {
		return PolicyReplayEntry{}, false
	}
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	s.purgeLocked(now)
	if node, ok := s.entries[key]; ok {
		s.mu.Unlock()
		return node.entry, false
	}
	var evictions uint64
	if len(s.entries) >= s.maxEntries {
		s.removeLocked(s.oldest[0])
		s.capEvictions++
		evictions = s.capEvictions
	}
	s.seq++
	entry := PolicyReplayEntry{
		UserID:     userID,
		APIKeyID:   apiKeyID,
		BlockID:    fmt.Sprintf("%s-%d", s.prefix, s.seq),
		Category:   category,
		StatusCode: statusCode,
		FirstSeen:  observedAt,
		ExpiresAt:  expiresAt,
		Digest:     digest,
		Tentative:  true,
	}
	node := &policyReplayNode{entry: entry, seq: s.seq}
	s.entries[key] = node
	s.blocks[entry.BlockID] = key
	heap.Push(&s.oldest, node)
	s.mu.Unlock()
	if evictions != 0 {
		log.Warnf("policy replay: capacity evicted the oldest active entry limit=%d capacity_evictions=%d", s.maxEntries, evictions)
	}
	return entry, true
}

// ConfirmTentative 把指定指纹的暂定项转正（竞速全败）。已是正式项或不存在都幂等返回 false。
// 必须带本波新建的那一代 BlockID（SWE-2 19:25，照 Release 的代 ID 幂等写法）：
// 前波晚结算时若指纹已被管理员解除/过期并由后波新建一代，BlockID 对不上就不动后波的条目。
func (s *PolicyReplayStore) ConfirmTentative(userID int, digest [32]byte, blockID string) bool {
	if s == nil || userID <= 0 || blockID == "" {
		return false
	}
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	defer s.mu.Unlock()
	node, ok := s.entries[key]
	if !ok || !node.entry.Tentative || node.entry.BlockID != blockID {
		return false
	}
	node.entry.Tentative = false
	return true
}

// RevokeTentative 撤销指定指纹的暂定项（竞速有人成功交付）。只删仍是暂定的——
// 已转正、已过期、不存在都不动，返回是否真的撤销了一条。
// 必须带本波新建的那一代 BlockID（SWE-2 19:25，照 Release 的代 ID 幂等写法）：
// 前波晚结算误撤后波暂定项是真实竞态——BlockID 对不上就不动。
func (s *PolicyReplayStore) RevokeTentative(userID int, digest [32]byte, blockID string) bool {
	if s == nil || userID <= 0 || blockID == "" {
		return false
	}
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	defer s.mu.Unlock()
	node, ok := s.entries[key]
	if !ok || !node.entry.Tentative || node.entry.BlockID != blockID {
		return false
	}
	s.removeLocked(node)
	return true
}

// Release 按代 ID 解除一条拦截（管理员动作），返回被解除的那一代。
//
// 已过期、已解除、未知 ID 都返回 false，且都不报错——幂等。旧代的 ID 只指向旧代，
// 不会删掉同指纹的新一代（管理员解除后同内容可以再让上游判一次，判出来的新代要接着拦）。
func (s *PolicyReplayStore) Release(blockID string) (PolicyReplayEntry, bool) {
	if s == nil {
		return PolicyReplayEntry{}, false
	}
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return PolicyReplayEntry{}, false
	}
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked(now)
	key, ok := s.blocks[blockID]
	if !ok {
		return PolicyReplayEntry{}, false
	}
	node, ok := s.entries[key]
	if !ok || node.entry.BlockID != blockID {
		return PolicyReplayEntry{}, false
	}
	s.removeLocked(node)
	return node.entry, true
}

// Len 报告当前存活的条目数（管理员视图/测试用，不参与判定）。
func (s *PolicyReplayStore) Len() int {
	if s == nil {
		return 0
	}
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked(now)
	return len(s.entries)
}

// CapacityEvictions counts forced evictions of still-active entries. Expiry,
// administrator release and table reset do not increment it.
func (s *PolicyReplayStore) CapacityEvictions() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.capEvictions
}

func (s *PolicyReplayStore) purgeLocked(now time.Time) {
	for len(s.oldest) > 0 && !now.Before(s.oldest[0].entry.ExpiresAt) {
		s.removeLocked(s.oldest[0])
	}
}

func (s *PolicyReplayStore) removeLocked(node *policyReplayNode) {
	heap.Remove(&s.oldest, node.index)
	entry := node.entry
	delete(s.entries, policyReplayKey{userID: entry.UserID, digest: entry.Digest})
	delete(s.blocks, entry.BlockID)
}
