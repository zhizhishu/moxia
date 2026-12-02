package op

import (
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// relayLogModelFilterCols are the model-name columns referenced by the provider LIKE
// predicates. They are TRIMmed because normalizeModelForTaxonomy (the Go/web side of the
// same rule) applies TrimSpace before matching, so a stored name carrying padding
// (" gpt-4o ") is the openai provider on those paths; comparing the raw column made the
// identical row invisible to the DB path.
var relayLogModelFilterCols = []string{"LOWER(TRIM(actual_model_name))", "LOWER(TRIM(request_model_name))"}

func relayLogApplyScopeRaw(query *gorm.DB, scope *model.RelayLogScope, mode relayLogSeveritySQLMode) *gorm.DB {
	if scope == nil {
		return query
	}
	if scope.UserID > 0 {
		query = query.Where("user_id = ?", scope.UserID)
	}
	if scope.APIKeyID > 0 {
		query = query.Where("api_key_id = ?", scope.APIKeyID)
	}
	if scope.Endpoint != "" {
		// Family match: exact, or "<family>_<variant>" (e.g. filter "gemini"
		// also catches "gemini_generate_content"; "images" catches
		// "images_generations"; "videos" catches "videos_poll"). Kept in sync
		// with relayLogEndpointMatches (memory path) and the SSE tail path.
		query = query.Where("request_endpoint = ? OR request_endpoint LIKE ? ESCAPE '\\'", scope.Endpoint, escapeLogEndpointLike(scope.Endpoint)+`\_%`)
	}
	if scope.Model != "" {
		m := strings.ToLower(strings.TrimSpace(scope.Model))
		// TRIM the columns too: relayLogModelMatches trims both sides before comparing,
		// so a row whose stored model name carries padding (" gpt-4o ") is a match on the
		// cache/SSE path. Comparing LOWER(col) here without TRIM made the same row
		// invisible to the DB path — a filter that "works until the row moves from the
		// in-memory cache into the database".
		if scope.UserProjection {
			query = query.Where("LOWER(TRIM(request_model_name)) = ?", m)
		} else {
			query = query.Where("LOWER(TRIM(request_model_name)) = ? OR LOWER(TRIM(actual_model_name)) = ?", m, m)
		}
	}
	modelFilterCols := relayLogModelFilterCols
	if scope.UserProjection {
		modelFilterCols = []string{"LOWER(TRIM(request_model_name))"}
	}
	if scope.Provider != "" {
		providerKey := strings.ToLower(strings.TrimSpace(scope.Provider))
		prefixes, ok := ProviderTaxonomyPrefixes[providerKey]
		if !ok {
			// Unknown provider: reject/match nothing.
			query = query.Where("1 = 0")
		} else {
			var conditions []string
			var args []interface{}

			// Model basename prefix conditions (e.g. "gpt%", "%/gpt%")
			for _, prefix := range prefixes {
				escaped := escapeLogEndpointLike(prefix)
				patternStart := escaped + "%"
				patternSlash := "%/" + escaped + "%"
				for _, col := range modelFilterCols {
					conditions = append(conditions, col+" LIKE ? ESCAPE '\\'", col+" LIKE ? ESCAPE '\\'")
					args = append(args, patternStart, patternSlash)
				}
			}

			// Provider path prefix conditions (e.g. "openai/%" or "openai-%/" or "openai_%/").
			// The trailing "/" is required: modelMatchesProviderPrefixes only accepts a
			// "<provider>-"/"<provider>_" token as a *path* prefix (the segment before a
			// slash), so a bare basename like "openai_gpt" is NOT the openai provider. The
			// meta special case below already spells the path form ("meta-%/%"); the generic
			// hyphen/underscore patterns used to omit it and over-matched bare basenames.
			// Kept in sync with modelMatchesProviderPrefixes (memory/SSE path).
			escapedProv := escapeLogEndpointLike(providerKey)
			provSlash := escapedProv + "/%"
			provSubSlash := "%/" + escapedProv + "/%"
			provHyphen := escapedProv + "-%/"
			provUnderscore := escapedProv + "_%/"
			for _, col := range modelFilterCols {
				conditions = append(conditions,
					col+" LIKE ? ESCAPE '\\'",
					col+" LIKE ? ESCAPE '\\'",
					col+" LIKE ? ESCAPE '\\'",
					col+" LIKE ? ESCAPE '\\'",
				)
				args = append(args, provSlash, provSubSlash, provHyphen, provUnderscore)
			}
			if providerKey == "meta" {
				for _, col := range modelFilterCols {
					conditions = append(conditions, col+" LIKE ? ESCAPE '\\'", col+" LIKE ? ESCAPE '\\'")
					args = append(args, "meta-llama/%", "meta-%/%")
				}
			}

			if len(conditions) > 0 {
				query = query.Where(strings.Join(conditions, " OR "), args...)
			}
		}
	}
	if scope.Severity != "" {
		expr, args := relayLogSeverityBucketSQL(mode, scope.Severity)
		query = query.Where(expr, args...)
	}
	if scope.RetriedOnly {
		// 不写 COALESCE(total_attempts,0) > 1: 那会把列变成表达式, 索引直接失效
		// (实测 10 万行 990ms → 有索引后 10ms 量级)。语义完全等价 ——
		// SQL 里 NULL > 1 为 NULL 即不匹配, 而 Go 侧 relayLogMatchScope 用的是
		// TotalAttempts <= 1 排除, NULL 读出来是 0, 同样不匹配。
		query = query.Where("total_attempts > 1")
	}
	if scope.HideModelTest {
		// Exclude channel-test probe endpoints ("model_test", "model_test_responses", …).
		// The underscore is escaped so it matches literally, not as a LIKE wildcard.
		query = query.Where(`request_endpoint NOT LIKE ? ESCAPE '\'`, `model\_test%`)
	}
	if scope.UpstreamModelMismatch != nil && !scope.UserProjection {
		// Explicit IS NOT NULL keeps the third state (upstream declared nothing) out of
		// both buckets — a plain `= ?` comparison would already drop NULLs, but stating it
		// makes the tri-state contract obvious to the next reader.
		query = query.Where("upstream_model_mismatch IS NOT NULL AND upstream_model_mismatch = ?", *scope.UpstreamModelMismatch)
	}
	return query
}

// relayLogApplyScope 应用全部 scope 条件, 含关键词搜索。
//
// 用于计数 / 导出 / 严重程度统计这类"本来就要全量扫"的路径:
// 它们没有 LIMIT 可早停, 直接让 SQL 用窄表子查询取交集最省。
func relayLogApplyScope(query *gorm.DB, scope *model.RelayLogScope) *gorm.DB {
	return relayLogApplyScopeMode(query, scope, relayLogSeveritySQLModeForScope(query, scope))
}

// relayLogApplyScopeMode 与 relayLogApplyScope 相同，但严重程度谓词用调用方已经
// 定好的 mode。计数把 WHERE 和 SUM(CASE) 放在同一条 SQL 里，两边必须是同一次
// 探测的结果，不能各探一次（回填刚好跑完时会一个走列、一个走 TRIM）。
func relayLogApplyScopeMode(query *gorm.DB, scope *model.RelayLogScope, mode relayLogSeveritySQLMode) *gorm.DB {
	query = relayLogApplyScopeRaw(query, scope, mode)
	if scope == nil {
		return query
	}
	return relayLogApplySearch(query, scope.Search, scope.UserProjection)
}

// relayLogApplyScopeBase 只应用 scope 里那些"主表自身能判断"的条件, 不含关键词搜索。
//
// 为什么需要这个变体: 列表路径的搜索改用"窄表先取 id + 主表按 id 取行"的两步写法
// (见 RelayLogList), 如果这里再把搜索套一遍, 就变成"慢的 id IN (子查询) 再叠一次
// 快的两步查询"——两边重复干活, 实测反而比优化前更慢(97ms vs 1.5ms)。
// 计数/导出等没有 LIMIT、也无需早停的路径仍走 relayLogApplyScope。
func relayLogApplyScopeBase(query *gorm.DB, scope *model.RelayLogScope) *gorm.DB {
	return relayLogApplyScopeRaw(query, scope, relayLogSeveritySQLModeForScope(query, scope))
}
