package snapshot

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/zhizhishu/moxia/internal/model"
)

// Exact current operator material for *read-only* log views. Cache against the
// immutable channel snapshot itself: updates, rotation and deletion invalidate
// it. No database queries, no registry of user-supplied credentials.
type logCredentialIndex struct {
	state *cacheState[int, model.Channel]
	mask  *strings.Replacer
}

var logCredentials atomic.Pointer[logCredentialIndex]
var logCredentialMu sync.Mutex

func currentLogCredentials() *strings.Replacer {
	s := Channels.state.Load()
	if idx := logCredentials.Load(); idx != nil && idx.state == s {
		return idx.mask
	}
	logCredentialMu.Lock()
	defer logCredentialMu.Unlock()
	s = Channels.state.Load()
	if idx := logCredentials.Load(); idx != nil && idx.state == s {
		return idx.mask
	}
	values := map[string]struct{}{}
	add := func(v string) {
		if v == "" {
			return
		}
		values[v] = struct{}{}
		values[url.QueryEscape(v)] = struct{}{}
	}
	if s != nil {
		for _, ch := range s.values {
			for _, k := range ch.Keys {
				add(k.ChannelKey)
			}
			for _, h := range ch.CustomHeader {
				name := strings.ToLower(strings.TrimSpace(h.HeaderKey))
				switch name {
				case "user-agent", "accept", "accept-encoding", "content-type", "anthropic-version", "anthropic-beta":
					continue
				}
				add(h.HeaderValue)
				if scheme, v, ok := strings.Cut(h.HeaderValue, " "); ok && (strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
					add(strings.TrimSpace(v))
				}
				if name == "cookie" {
					cookies, _ := http.ParseCookie(h.HeaderValue)
					for _, cookie := range cookies {
						add(cookie.Value)
					}
				}
			}
			for _, base := range ch.BaseUrls {
				addLogURLCredentials(base.URL, add)
			}
			if ch.ChannelProxy != nil {
				addLogURLCredentials(*ch.ChannelProxy, add)
			}
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	pairs := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		pairs = append(pairs, k, "[已省略]")
	}
	idx := &logCredentialIndex{state: s}
	if len(pairs) != 0 {
		idx.mask = strings.NewReplacer(pairs...)
	}
	logCredentials.Store(idx)
	return idx.mask
}

func addLogURLCredentials(raw string, add func(string)) {
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	if u.User != nil {
		v, _ := u.User.Password()
		add(v)
	}
	for k, values := range u.Query() {
		switch strings.ToLower(k) {
		case "key", "api_key", "api-key", "apikey", "token", "access_token", "auth", "signature", "sig":
			for _, v := range values {
				add(v)
			}
		}
	}
}

// OperatorLogText projects a stored string without modifying the database,
// stored chunks, debug capture, user traffic or any model input.
func OperatorLogText(raw string) string {
	if raw == "" {
		return raw
	}
	r := currentLogCredentials()
	if r == nil {
		return raw
	}
	// A JSON string may spell the same operator value using arbitrary Unicode
	// escapes. Decode each string independently (not a map: duplicate keys,
	// ordering, whitespace and large number spellings must survive).
	t := strings.TrimSpace(raw)
	if len(t) == 0 || (t[0] != '{' && t[0] != '[' && t[0] != '"') || !json.Valid([]byte(raw)) {
		return r.Replace(raw)
	}
	var out strings.Builder
	last := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		start := i
		i++
		for raw[i] != '"' {
			if raw[i] == '\\' {
				i++
			}
			i++
		}
		lexeme := raw[start : i+1]
		plain := lexeme[1 : len(lexeme)-1]
		if strings.ContainsRune(plain, '\\') {
			if json.Unmarshal([]byte(lexeme), &plain) != nil {
				continue
			}
		}
		if masked := r.Replace(plain); masked != plain {
			out.WriteString(raw[last:start])
			encoded, _ := json.Marshal(masked)
			out.Write(encoded)
			last = i + 1
		}
	}
	if last == 0 {
		return raw
	}
	out.WriteString(raw[last:])
	return out.String()
}
