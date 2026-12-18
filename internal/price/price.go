package price

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/client"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// ModelsDevURL is the price library. A var only so tests can point it at a fake server;
// Go tests never fetch the live library.
var ModelsDevURL = "https://models.dev/api.json"

// Provider is the fixed provider order used when the same model id appears under several
// providers. The model's own vendor always wins (see vendorForModel); otherwise the first
// provider in this order that has a non-zero price wins.
var Provider = []string{
	"openai",     // GPT 系列
	"anthropic",  // Claude 系列
	"google",     // Gemini 系列
	"deepseek",   // DeepSeek 系列
	"xai",        // Grok 系列
	"alibaba",    // Qwen 系列
	"zhipuai",    // GLM 系列
	"minimax",    // MiniMax 系列
	"moonshotai", // Kimi/Moonshot
	"v0",         // v0 系列
	"meta",       // Muse 系列 (Meta)
}

// vendorPrefixes maps a model-name prefix to the models.dev provider that makes it.
var vendorPrefixes = []struct {
	provider string
	prefixes []string
}{
	{"openai", []string{"gpt", "o1", "o3", "o4", "chatgpt", "text-embedding", "dall-e", "whisper", "tts-", "codex", "sora"}},
	{"anthropic", []string{"claude"}},
	{"google", []string{"gemini", "gemma", "imagen", "veo"}},
	{"deepseek", []string{"deepseek"}},
	{"xai", []string{"grok"}},
	{"alibaba", []string{"qwen", "qwq", "qvq", "wan"}},
	{"zhipuai", []string{"glm", "chatglm", "cogview"}},
	{"minimax", []string{"minimax", "abab"}},
	{"moonshotai", []string{"kimi", "moonshot"}},
	{"v0", []string{"v0-"}},
	{"meta", []string{"muse"}},
}

// vendorForModel returns the models.dev provider that makes this model, or "".
func vendorForModel(id string) string {
	id = strings.ToLower(id)
	for _, v := range vendorPrefixes {
		for _, p := range v.prefixes {
			if strings.HasPrefix(id, p) {
				return v.provider
			}
		}
	}
	return ""
}

var (
	// MinLibraryModels is the smallest library a fetch may return before it is treated
	// as broken. A var so tests can lower it.
	MinLibraryModels = 50
	// lastFetchedCount is the size of the previous good fetch; a fetch that comes back
	// under half of it is treated as broken too.
	lastFetchedCount int
	lastUpdateTime   time.Time
	fetchMu          sync.Mutex
)

// ErrLibraryTooSmall means models.dev answered but with far fewer priced models than
// expected (a partial or broken response). Nothing is written in that case.
var ErrLibraryTooSmall = errors.New("models.dev returned too few priced models")

type modelsDevCatalog map[string]struct {
	Models map[string]struct {
		ID    string      `json:"id"`
		Cost  libraryCost `json:"cost"`
		Limit ModelLimit  `json:"limit"`
	} `json:"models"`
}

// parseLibrary turns a models.dev catalog into lowercase-id -> token price. Only
// non-zero prices count. The model's own vendor wins; otherwise the fixed Provider
// order decides. Per-call prices never come from the library.
func parseLibrary(raw modelsDevCatalog) map[string]model.LLMPrice {
	out := make(map[string]model.LLMPrice)
	fromVendor := make(map[string]bool)
	for _, provider := range Provider {
		for key, m := range raw[provider].Models {
			id := strings.ToLower(strings.TrimSpace(m.ID))
			if id == "" {
				id = strings.ToLower(strings.TrimSpace(key))
			}
			if id == "" {
				continue
			}
			cost := m.Cost.LLMPrice
			cost.ContextRates = m.Cost.contextRates(provider, id)
			cost.PerCall = 0
			if cost.TokenPriceIsZero() || cost.Input < 0 || cost.Output < 0 || cost.CacheRead < 0 || cost.CacheWrite < 0 ||
				cost.ImageInputPrice < 0 || cost.ImageCacheReadPrice < 0 || cost.ImageOutputPrice < 0 || cost.TextOutputPrice < 0 {
				continue
			}
			isVendor := vendorForModel(id) == provider
			if _, ok := out[id]; ok {
				if !isVendor || fromVendor[id] {
					continue
				}
			}
			if previous, ok := CatalogPrice(id); ok {
				cost = withMatchingSplitRates(cost, previous)
			}
			out[id] = cost
			fromVendor[id] = isVendor
		}
	}
	return out
}

// fetchSnapshot downloads models.dev through the system-proxy HTTP client (no channel
// key or other credential is sent), parses it, and checks that the answer is not
// abnormally small. A preview must not publish display limits.
// Callers hold fetchMu.
func fetchSnapshot(ctx context.Context, publishLimits bool) (map[string]model.LLMPrice, error) {
	// The app's system-proxy client: through proxy_url when one is set, direct otherwise.
	proxyURL, _ := op.SettingGetString(model.SettingKeyProxyURL)
	httpClient, err := client.GetHTTPClientSystemProxy(strings.TrimSpace(proxyURL) != "")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ModelsDevURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch LLM info: %s", resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	var raw modelsDevCatalog
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse LLM info: %w", err)
	}
	lib := parseLibrary(raw)
	if len(lib) < MinLibraryModels || (lastFetchedCount > 0 && len(lib) < lastFetchedCount/2) {
		return nil, fmt.Errorf("%w: got %d", ErrLibraryTooSmall, len(lib))
	}
	if publishLimits {
		limits := collectLimits(raw)
		if len(limits) > 0 {
			index := indexLimits(limits)
			llmPriceLock.Lock()
			liveLimits = index
			llmPriceLock.Unlock()
		}
	}
	return lib, nil
}

// latestLibrary is the newest good models.dev fetch, whether it came from a preview
// (not merged) or from a merge. Apply checks the ticked prices against it, so a
// library that moved after the preview is a conflict. Guarded by fetchMu.
var (
	latestLibrary   map[string]model.LLMPrice
	latestLibraryAt time.Time
)

// FetchSnapshot fetches models.dev without touching the billing catalog (a preview).
func FetchSnapshot(ctx context.Context) (map[string]model.LLMPrice, time.Time, error) {
	fetchMu.Lock()
	defer fetchMu.Unlock()
	lib, err := fetchSnapshot(ctx, false)
	if err != nil {
		return nil, time.Time{}, err
	}
	latestLibrary, latestLibraryAt = lib, time.Now()
	return lib, latestLibraryAt, nil
}

// LatestLibraryPrice is what the billing catalog would hold for name once the newest
// fetch were merged into it: the newest fetch wins, the catalog fills the rest. The
// lookup order matches CatalogPrice on a merged map (full name first, then the last
// "/" or ":" segment).
func LatestLibraryPrice(modelName string) (model.LLMPrice, bool) {
	fetchMu.Lock()
	lib := latestLibrary
	fetchMu.Unlock()
	return libraryViewPrice(lib, modelName)
}

func priceNames(modelName string) []string {
	name := strings.ToLower(strings.TrimSpace(modelName))
	keys := []string{name}
	if i := strings.LastIndexAny(name, "/:"); i >= 0 && i+1 < len(name) {
		keys = append(keys, name[i+1:])
	}
	for _, k := range keys {
		short := k[strings.LastIndexAny(k, "/:")+1:]
		if strings.HasPrefix(short, "claude-") {
			if alt := alternateVersionSeparator(k); alt != "" {
				keys = append(keys, alt)
			}
		}
	}
	return keys
}

func libraryViewPrice(lib map[string]model.LLMPrice, modelName string) (model.LLMPrice, bool) {
	llmPriceLock.RLock()
	defer llmPriceLock.RUnlock()
	for _, k := range priceNames(modelName) {
		if p, ok := lib[k]; ok && !p.TokenPriceIsZero() {
			return p, true
		}
		if p, ok := llmPrice[k]; ok && !p.TokenPriceIsZero() {
			return p, true
		}
	}
	return model.LLMPrice{}, false
}

// FetchLibrary fetches models.dev and merges it into the billing catalog. Only the
// auto-sync task and the old "refresh library" endpoint call it; a preview uses
// FetchSnapshot instead. On any error the catalog is left as is.
func FetchLibrary(ctx context.Context) (map[string]model.LLMPrice, error) {
	fetchMu.Lock()
	defer fetchMu.Unlock()
	lib, err := fetchSnapshot(ctx, true)
	if err != nil {
		return nil, err
	}
	mergeCatalog(lib)
	lastFetchedCount = len(lib)
	lastUpdateTime = time.Now()
	latestLibrary, latestLibraryAt = lib, lastUpdateTime
	return lib, nil
}

// mergeCatalog writes prices into the billing catalog in one critical section, so
// billing never reads a half-merged map.
func mergeCatalog(prices map[string]model.LLMPrice) {
	llmPriceLock.Lock()
	for id, cost := range prices {
		llmPrice[id] = cost
	}
	llmPriceLock.Unlock()
}

// UpdateLLMPrice refreshes the in-memory catalog only. It never writes price rows.
func UpdateLLMPrice(ctx context.Context) error {
	log.Debugf("update LLM price task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("update LLM price task finished, update time: %s", time.Since(startTime))
	}()
	_, err := FetchLibrary(ctx)
	return err
}

// CatalogPrice is the library price for a model: the in-memory catalog (built-in
// snapshot merged with every good models.dev fetch), ignoring price rows. Like
// GetLLMPrice it retries a vendor-prefixed name ("openai/gpt-x") by its last segment.
func CatalogPrice(modelName string) (model.LLMPrice, bool) {
	llmPriceLock.RLock()
	defer llmPriceLock.RUnlock()
	for _, k := range priceNames(modelName) {
		if p, ok := llmPrice[k]; ok && !p.TokenPriceIsZero() {
			return p, true
		}
	}
	return model.LLMPrice{}, false
}

func GetLastUpdateTime() time.Time {
	return lastUpdateTime
}

// SetLLMPrice 覆盖某个模型的内置价格（进程内，不落库）。
//
// 两个用途：
//  1. 测试要在不起 DB、不联外网的条件下构造价格场景（例如验证视频按次计费）。
//  2. 运维临时调整某个型号的价格而不想动 models.dev 目录。
//
// 注意 DB 里的 LLMInfo 行优先级更高（见 lookupLLMPrice）：这里改的是内置目录，
// 不是"最终生效价"。传入零值等于删除这条覆盖。
func SetLLMPrice(modelName string, p model.LLMPrice) {
	name := strings.ToLower(strings.TrimSpace(modelName))
	if name == "" {
		return
	}
	llmPriceLock.Lock()
	defer llmPriceLock.Unlock()
	if p.IsZero() {
		delete(llmPrice, name)
		return
	}
	llmPrice[name] = p
}

func GetLLMPrice(modelName string) *model.LLMPrice {
	keys := priceNames(modelName)
	// A non-zero DB row wins over every catalog fallback; never overlay manual prices.
	for _, k := range keys {
		if info, ok := op.LLMGetInfo(k); ok && !info.IsZero() {
			if info.Source != model.LLMSourceLibrary {
				info.ContextRates = ""
			} else if p, ok := CatalogPrice(k); ok {
				info.LLMPrice = withMatchingSplitRates(info.LLMPrice, p)
			}
			return &info.LLMPrice
		}
	}
	llmPriceLock.RLock()
	defer llmPriceLock.RUnlock()
	for _, k := range keys {
		if p, ok := llmPrice[k]; ok {
			p.ContextRates = "" // A catalog fallback is not an approved row.
			return &p
		}
	}
	return nil
}

// Some libraries omit detailed prices. Preserve them only on the same base quote.
func withMatchingSplitRates(p, source model.LLMPrice) model.LLMPrice {
	if p.Input != source.Input || p.Output != source.Output || p.CacheRead != source.CacheRead || p.CacheWrite != source.CacheWrite {
		return p
	}
	if p.ImageInputPrice == 0 {
		p.ImageInputPrice = source.ImageInputPrice
	}
	if p.ImageOutputPrice == 0 {
		p.ImageOutputPrice = source.ImageOutputPrice
	}
	if p.ImageCacheReadPrice == 0 {
		p.ImageCacheReadPrice = source.ImageCacheReadPrice
	}
	if p.TextOutputPrice == 0 {
		p.TextOutputPrice = source.TextOutputPrice
	}
	return p
}

// Priced reports whether billing would actually charge for the model: it resolves
// the price exactly the way billing does (GetLLMPrice: a non-zero DB row wins,
// otherwise the built-in catalog with the vendor-prefix fallback) and asks whether
// any rate is set. Display-only — it changes no billing behaviour (next-1129).
func Priced(modelName string) bool {
	p := GetLLMPrice(modelName)
	return p != nil && !p.IsZero()
}
