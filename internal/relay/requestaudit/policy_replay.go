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
	"bytes"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PolicyReplayTTL 是一条拦截的存活时长：首次明确拒绝起算 10 分钟，本地命中不续期。
const PolicyReplayTTL = 10 * time.Minute

// PolicyReplayDigestVersion 是指纹第一段：口径一改就升版本，旧键自然不再命中。
const PolicyReplayDigestVersion = "policy-replay/v1"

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
	var zero [32]byte
	if len(body) == 0 {
		return zero, false
	}
	mediaType, params, mimeErr := mime.ParseMediaType(strings.TrimSpace(contentType))
	if mimeErr == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		return policyReplayMultipartDigest(params["boundary"], body)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return policyReplayJSONDigest(trimmed)
	}
	if mimeErr == nil && strings.EqualFold(mediaType, "application/json") {
		// 声明是 JSON 却解析不出来：不猜、不截断，沿原路径。
		return zero, false
	}
	return policyReplayRawDigest(body), true
}

// policyReplayRawDigest 处理非 JSON、非 multipart 的正文（音频字节、表单等）：
// 正文本身就是完整有序内容，原样进哈希。
func policyReplayRawDigest(body []byte) [32]byte {
	w := newPolicyReplayHasher(policyReplayShapeRaw)
	w.writePart(body)
	return w.sum()
}

// policyReplayJSONDigest 规范化 JSON 后取摘要。键序排序、数字保持原文。
func policyReplayJSONDigest(body []byte) ([32]byte, bool) {
	var zero [32]byte
	decoder := json.NewDecoder(bytes.NewReader(body))
	// UseNumber：数字保持字面量，不经过 float64（大整数/长小数不会走样）。
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return zero, false
	}
	// 尾部只允许空白：多段 JSON（NDJSON 之类）不猜，按「拿不到完整内容」处理。
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return zero, false
	}
	var buf bytes.Buffer
	if !writePolicyReplayCanonical(&buf, root, true) {
		return zero, false
	}
	w := newPolicyReplayHasher(policyReplayShapeJSON)
	w.writePart(buf.Bytes())
	return w.sum(), true
}

// policyReplayMultipartDigest 按 part 出现顺序哈希「字段名 + 该 part 内容的摘要」。
//
// 文件名、part 头（Content-Type 等）不进哈希：换个文件名还是同一份内容；内容字节变了
// 才算变了内容。读不出 part 流就不出指纹。
func policyReplayMultipartDigest(boundary string, body []byte) ([32]byte, bool) {
	var zero [32]byte
	if strings.TrimSpace(boundary) == "" {
		return zero, false
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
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
		w.writePart([]byte(part.FormName()))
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

// writePolicyReplayCanonical 把解析后的 JSON 值写成规范化文本：
// 对象键升序、数组保持原顺序、字符串用 Go 的确定性转义、数字用原文。
// topLevel 为真时先剔除不参与指纹的顶层字段。
func writePolicyReplayCanonical(buf *bytes.Buffer, value any, topLevel bool) bool {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			if topLevel && policyReplayIgnoresField(key) {
				continue
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteString(strconv.Quote(key))
			buf.WriteByte(':')
			if !writePolicyReplayCanonical(buf, v[key], false) {
				return false
			}
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				buf.WriteByte(',')
			}
			if !writePolicyReplayCanonical(buf, item, false) {
				return false
			}
		}
		buf.WriteByte(']')
	case string:
		buf.WriteString(strconv.Quote(v))
	case json.Number:
		// 只做合法性校验，不转成 float64：写回原字面量。
		if _, err := v.Int64(); err != nil {
			if _, ferr := v.Float64(); ferr != nil {
				return false
			}
		}
		buf.WriteString(v.String())
	case bool:
		if v {
			buf.WriteString("true")
			return true
		}
		buf.WriteString("false")
	case nil:
		buf.WriteString("null")
	default:
		return false
	}
	return true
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
}

type policyReplayKey struct {
	userID int
	digest [32]byte
}

// policyReplayMaxEntries 是表的内存上限：10 分钟窗口内正常不会到这个量级，
// 真到了就按首次时间淘汰最旧的，绝不无界增长。
const policyReplayMaxEntries = 8192

// PolicyReplayStore 是进程内的重发拦截表：键 = 用户 ID + 完整内容摘要，
// 值 = 首次时间 / 失效时间 / 拒绝类别 / 记录代 ID。
type PolicyReplayStore struct {
	mu      sync.Mutex
	entries map[policyReplayKey]PolicyReplayEntry
	// blocks 是代 ID 到键的反查索引：管理员按代 ID 解除用（旧代 ID 解不掉新一代）。
	blocks map[string]policyReplayKey
	seq    uint64
	prefix string
	now    func() time.Time
}

// NewPolicyReplayStore 造一张空表。now 默认 time.Now（测试注入假时钟用 SetClock）。
func NewPolicyReplayStore() *PolicyReplayStore {
	return &PolicyReplayStore{
		entries: make(map[policyReplayKey]PolicyReplayEntry),
		blocks:  make(map[string]policyReplayKey),
		prefix:  newPolicyBlockPrefix(),
		now:     time.Now,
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
	s.entries = make(map[policyReplayKey]PolicyReplayEntry)
	s.blocks = make(map[string]policyReplayKey)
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
	entry, ok := s.entries[key]
	if !ok {
		return PolicyReplayEntry{}, false
	}
	if !now.Before(entry.ExpiresAt) {
		// 到期即失效：顺手清掉，下一次真实上游判定照常发生。
		delete(s.entries, key)
		delete(s.blocks, entry.BlockID)
		return PolicyReplayEntry{}, false
	}
	return entry, true
}

// Mark 记下「这个用户的这份内容被上游按结构化政策拒绝了一次」。
//
// 同一指纹只留**第一代**：已有存活的一代就原样返回、不新建代、不续期（本地命中与并行
// 的同类拒绝都不能把 10 分钟往后推）。返回值 created 表示这次真的新建了一代。
// 写入时顺便清理过期项。
func (s *PolicyReplayStore) Mark(userID int, digest [32]byte, category string, apiKeyID, statusCode int) (PolicyReplayEntry, bool) {
	if s == nil || userID <= 0 {
		return PolicyReplayEntry{}, false
	}
	now := s.clock()
	key := policyReplayKey{userID: userID, digest: digest}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked(now)
	if entry, ok := s.entries[key]; ok {
		return entry, false
	}
	s.seq++
	entry := PolicyReplayEntry{
		UserID:     userID,
		APIKeyID:   apiKeyID,
		BlockID:    fmt.Sprintf("%s-%d", s.prefix, s.seq),
		Category:   category,
		StatusCode: statusCode,
		FirstSeen:  now,
		// 失效时间取整秒：这一代会被写进管理员视图（request_audit_records.policy_expires_at）
		// 再读回来，整秒值经 SQLite 往返仍是同一个时刻——同一次拒绝的第一次记录与后续
		// 重发记录能逐字对上（亚秒精度在库里可能与内存里的值对不上）。
		ExpiresAt: now.Truncate(time.Second).Add(PolicyReplayTTL),
		Digest:    digest,
	}
	s.entries[key] = entry
	s.blocks[entry.BlockID] = key
	s.enforceCapLocked()
	return entry, true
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
	delete(s.blocks, blockID)
	entry, ok := s.entries[key]
	if !ok || entry.BlockID != blockID {
		return PolicyReplayEntry{}, false
	}
	delete(s.entries, key)
	return entry, true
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

func (s *PolicyReplayStore) purgeLocked(now time.Time) {
	for key, entry := range s.entries {
		if !now.Before(entry.ExpiresAt) {
			delete(s.entries, key)
			delete(s.blocks, entry.BlockID)
		}
	}
}

func (s *PolicyReplayStore) enforceCapLocked() {
	if len(s.entries) <= policyReplayMaxEntries {
		return
	}
	type aged struct {
		key   policyReplayKey
		first time.Time
	}
	all := make([]aged, 0, len(s.entries))
	for key, entry := range s.entries {
		all = append(all, aged{key: key, first: entry.FirstSeen})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].first.Before(all[j].first) })
	for _, item := range all {
		if len(s.entries) <= policyReplayMaxEntries {
			return
		}
		if entry, ok := s.entries[item.key]; ok {
			delete(s.blocks, entry.BlockID)
		}
		delete(s.entries, item.key)
	}
}
