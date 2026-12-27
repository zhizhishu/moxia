package requestaudit

import (
	"container/list"
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

const maxProofs = 32768

// proofCache 只保存摘要和绝对失效时间。读取提升 LRU 位置，不延长寿命。
type proofCache struct {
	mu    sync.Mutex
	byKey map[[32]byte]*list.Element
	order list.List
}

type proof struct {
	key     [32]byte
	expires time.Time
}

func (c *proofCache) has(key [32]byte, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	item := c.byKey[key]
	if item == nil {
		return false
	}
	if !now.Before(item.Value.(proof).expires) {
		delete(c.byKey, key)
		c.order.Remove(item)
		return false
	}
	c.order.MoveToFront(item)
	return true
}

func (c *proofCache) remember(key [32]byte, expires time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil {
		c.byKey = make(map[[32]byte]*list.Element)
	}
	if old := c.byKey[key]; old != nil {
		c.order.Remove(old)
	}
	c.byKey[key] = c.order.PushFront(proof{key, expires})
	if c.order.Len() > maxProofs {
		item := c.order.Back()
		delete(c.byKey, item.Value.(proof).key)
		c.order.Remove(item)
	}
}

// 默认只用用户消息；显式工具意图规则可带有限事件类别，不给工具上下文发单元凭证。
type decisionInput struct {
	sample     []byte
	keys       [][32]byte
	incomplete bool
	withTools  bool
}

func (a *Auditor) prepareDecision(input RequestInput, rules []Rule, model string, channelID int) decisionInput {
	if input.Uncovered != "" || input.SampleOnly || input.MultipartBoundary != "" {
		return decisionInput{sample: Sample(input.Body), incomplete: input.SampleOnly || len(input.Body) > MaxSampleBytes}
	}
	retainContext := input.PolicyScope != "" && needsReviewContext(rules)
	root, _ := decodeJSONObject(input.Body)
	hint := ""
	if reviewsToolIntent(rules) {
		hint = recentToolIntent(root)
	}
	retainContext = retainContext || hint != ""
	units, chat := decisionUnitsFromObject(root, retainContext)
	if !chat {
		sample, cut := excerpt(string(input.Body), MaxSampleBytes)
		return decisionInput{sample: []byte(sample), incomplete: cut}
	}
	if len(units) == 0 {
		return decisionInput{}
	}
	domain := scopedDigest(fingerprint(nil, rules, model, channelID), input.PolicyScope)
	// A proof that the preceding request was safe alone cannot explain what the
	// current follow-up refers to. Keep two real user turns as context; older
	// unproved units remain review targets. Never include raw tool/assistant data.
	keepFrom := len(units) - 1
	if retainContext {
		keepFrom -= 2
	}
	now := a.now()
	kept := units[:0]
	var keys [][32]byte
	for i, unit := range units {
		h := sha256.New()
		h.Write(domain[:])
		h.Write([]byte(unit))
		key := [32]byte(h.Sum(nil))
		if i < keepFrom && a.proofs.has(key, now) {
			continue
		}
		kept = append(kept, unit)
		keys = append(keys, key)
	}
	// 为最新一条保留独立预算，避免大段历史挤掉它。
	latest := kept[len(kept)-1]
	budget := MaxSampleBytes - len(hint)
	if hint != "" {
		// An intent verdict cannot prove that an isolated prior turn is safe.
		keys = nil
	}
	if len(kept) == 1 {
		sample, cut := excerpt(latest, budget)
		return decisionInput{[]byte(hint + sample), keys, cut, hint != ""}
	}
	const sep = "\n\n"
	history := strings.Join(kept[:len(kept)-1], sep)
	available := budget - len(sep)
	current := min(len(latest), max(available/2, available-len(history)))
	prev, cutHistory := excerpt(history, available-current)
	last, cutLast := excerpt(latest, current)
	return decisionInput{[]byte(hint + prev + sep + last), keys, cutHistory || cutLast, hint != ""}
}
