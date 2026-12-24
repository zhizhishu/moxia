package requestaudit

import "strings"

// The relay publishes an immutable settings snapshot. Build once, before publishing;
// it is never a cache of request text, findings, or another tenant's configuration.
func (cfg *Config) PrepareLocalRules() {
	if cfg.Enabled && cfg.Local.Mode != ModeOff {
		cfg.localMatcher = compileLocalRules(cfg.Rules)
	}
}

type localRule struct {
	finding Finding
	words   []string
}

type localMatcher struct {
	rules   []localRule
	machine *literalMachine
}

func (cfg *Config) localRules() *localMatcher {
	if cfg.Local.Mode == ModeOff {
		return nil
	}
	if cfg.localMatcher != nil {
		return cfg.localMatcher
	}
	// Directly constructed configs can be edited between calls. Never publish or
	// reuse a derived plan for them without their owner's snapshot boundary.
	return compileLocalRules(cfg.Rules)
}

func compileLocalRules(rules []Rule) *localMatcher {
	m := &localMatcher{}
	count := 0
	for _, r := range rules {
		if !r.Enabled || len(r.Literals) == 0 {
			continue
		}
		rule := localRule{finding: Finding{
			Method: MethodLocal, RuleID: r.ID, Name: r.Name, Action: r.Action, Probability: 1,
		}}
		for _, word := range r.Literals {
			if word != "" {
				rule.words = append(rule.words, strings.ToLower(word))
				count++
			}
		}
		m.rules = append(m.rules, rule)
	}
	// Tiny dictionaries use Go's native substring search, without a trie.
	if count > 8 {
		m.machine = buildLiteralMachine(m.rules)
		if m.machine != nil {
			for i := range m.rules {
				m.rules[i].words = nil
			}
		}
	}
	return m
}

func (m *localMatcher) find(sample string) (findings []Finding, blocked bool) {
	if sample == "" {
		return nil, false
	}
	text := strings.ToLower(sample)
	var matched []bool
	if m.machine != nil {
		matched = m.machine.match(text, len(m.rules))
	}
	// Only this loop emits findings, once per rule in configuration order (not
	// by match offset, literal order, or trie traversal). A block does not hide
	// later findings within the same local stage.
	for i, r := range m.rules {
		if matched != nil {
			if !matched[i] {
				continue
			}
		} else if !containsAny(text, r.words) {
			continue
		}
		findings = append(findings, r.finding)
		blocked = blocked || r.finding.Action == ActionBlock
	}
	return findings, blocked
}

func containsAny(text string, words []string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// Sparse byte Aho-Corasick. Folding first, then matching bytes, is exactly
// strings.Contains(strings.ToLower(sample), strings.ToLower(word)), even for
// length-changing Unicode case mappings and an incomplete sampled UTF-8 rune.
type literalNode struct {
	next     map[byte]int
	fail     int
	suffix   int // nearest proper terminal suffix, 0 if none
	terminal int // 1-based ID for request-local deduplication
	owners   []int
}

type literalMachine struct {
	nodes     []literalNode
	root      [256]int
	terminals int
}

// Bound trie expansion for unusually long configuration entries. Falling back
// keeps ALL folded words and checks all rules; it never truncates the policy.
const maxLiteralNodes = 65536

func buildLiteralMachine(rules []localRule) *literalMachine {
	m := &literalMachine{nodes: []literalNode{{}}}
	for owner, r := range rules {
		for _, word := range r.words {
			if len(word) >= maxLiteralNodes {
				return nil // root plus this one path already exceeds the node bound
			}
			s := 0
			for i := 0; i < len(word); i++ {
				c := word[i]
				n := m.nodes[s].next[c]
				if n == 0 {
					if len(m.nodes) >= maxLiteralNodes {
						return nil
					}
					n = len(m.nodes)
					if m.nodes[s].next == nil {
						m.nodes[s].next = make(map[byte]int)
					}
					m.nodes[s].next[c] = n
					m.nodes = append(m.nodes, literalNode{})
				}
				s = n
			}
			node := &m.nodes[s]
			if node.terminal == 0 {
				m.terminals++
				node.terminal = m.terminals
			}
			if len(node.owners) == 0 || node.owners[len(node.owners)-1] != owner {
				node.owners = append(node.owners, owner)
			}
		}
	}
	var queue []int
	for c, child := range m.nodes[0].next {
		m.root[c] = child
		queue = append(queue, child)
	}
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		for c, child := range m.nodes[p].next {
			f := m.step(m.nodes[p].fail, c)
			m.nodes[child].fail = f
			if m.nodes[f].terminal != 0 {
				m.nodes[child].suffix = f
			} else {
				m.nodes[child].suffix = m.nodes[f].suffix
			}
			queue = append(queue, child)
		}
	}
	return m
}

func (m *literalMachine) step(s int, c byte) int {
	for s != 0 {
		if n := m.nodes[s].next[c]; n != 0 {
			return n
		}
		s = m.nodes[s].fail
	}
	return m.root[c]
}

func (m *literalMachine) match(text string, nRules int) []bool {
	hits := make([]bool, nRules)
	seen := make([]bool, m.terminals+1)
	s := 0
	for i := 0; i < len(text); i++ {
		s = m.step(s, text[i])
		t := s
		if m.nodes[t].terminal == 0 {
			t = m.nodes[t].suffix
		}
		for t != 0 {
			node := &m.nodes[t]
			if seen[node.terminal] {
				break // this terminal AND its suffix chain have already emitted
			}
			seen[node.terminal] = true
			for _, owner := range node.owners {
				hits[owner] = true
			}
			t = node.suffix
		}
	}
	return hits
}
