package op

import (
	"errors"
	"sync"

	"github.com/zhizhishu/moxia/internal/model"
)

// API Key 花费上限（MaxCost）的「检查 + 在途预留」，照 UserCanRelay 的做法。
//
// 以前只判「已完成请求的累计花费 < 上限」：同时发很多请求、或者一次提交很多异步出图任务，
// 在任何一笔落账之前全都能过闸，最后花的钱可以远超上限。访客 Key 归属管理员、不扣余额，
// 上限是它唯一的闸，所以这个漏洞对它影响最大；普通 Key 设了上限也是同一个口径。
//
// 短请求的在途额度只存在内存里。批图跨进程存活，随钱包收据事务写入 StatsAPIKey，
// 重启由原有统计缓存加载。两者共用上限；释放短请求绝不能动到批图的冻结额。
// 没设上限（MaxCost <= 0）的 Key 不占、不拦。

// ErrAPIKeyMaxCost：Key 的花费上限用完了（含在途）。
var ErrAPIKeyMaxCost = errors.New("API key has reached the max cost")

var (
	apiKeyQuotaMu       sync.Mutex
	apiKeyQuotaInflight = make(map[int]float64)
)

// APIKeySpent 是这把 Key 已经落账的累计花费（与中间件、实时语音同一个判据）。
func APIKeySpent(apiKeyID int) float64 {
	s := StatsAPIKeyGet(apiKeyID)
	return s.InputCost + s.OutputCost + s.BatchCost
}

// The caller holds apiKeyQuotaMu. Batch admission supplies the locked DB
// counters, not a possibly stale copy of the batch projection.
func apiKeyAvailable(key model.APIKey, stats model.StatsAPIKey) float64 {
	spent := stats.InputCost + stats.OutputCost + stats.BatchCost
	return key.MaxCost - spent - stats.BatchReserved - apiKeyQuotaInflight[key.ID]
}

// APIKeyReserve 为一次请求（或一条异步任务）在 Key 的上限里占一笔。
//
// amount <= 0：按 UserCanRelay 的默认量子占（userQuotaReserveOf）；
// amount > 0：已知要花多少（例如按张计费的异步出图），剩余不够就直接拒绝。
// 返回实际占的金额（没设上限时为 0），必须交给 APIKeyReleaseReserve 归还。
func APIKeyReserve(key model.APIKey, amount float64) (float64, error) {
	if key.ID <= 0 || key.MaxCost <= 0 {
		return 0, nil
	}
	// Same lock order as funded admission. No global Key lock during DB I/O.
	mu := lockUser(key.UserID)
	mu.Lock()
	defer mu.Unlock()
	apiKeyQuotaMu.Lock()
	defer apiKeyQuotaMu.Unlock()
	inflight := apiKeyQuotaInflight[key.ID]
	available := apiKeyAvailable(key, StatsAPIKeyGet(key.ID))
	if available <= userQuotaInflightEpsilon {
		return 0, ErrAPIKeyMaxCost
	}
	reservation := amount
	if reservation <= 0 {
		reservation = userQuotaReserveOf(available)
	} else if reservation > available+userQuotaInflightEpsilon {
		return 0, ErrAPIKeyMaxCost
	}
	apiKeyQuotaInflight[key.ID] = inflight + reservation
	return reservation, nil
}

// APIKeyReleaseReserve 归还 APIKeyReserve 占的那一笔。重复 / 多余的归还夹到 0。
func APIKeyReleaseReserve(apiKeyID int, reservation float64) {
	if apiKeyID <= 0 || reservation <= 0 {
		return
	}
	apiKeyQuotaMu.Lock()
	defer apiKeyQuotaMu.Unlock()
	remaining := maxFloat(apiKeyQuotaInflight[apiKeyID]-reservation, 0)
	if remaining <= userQuotaInflightEpsilon {
		delete(apiKeyQuotaInflight, apiKeyID)
		return
	}
	apiKeyQuotaInflight[apiKeyID] = remaining
}

// APIKeyInflight 是这把 Key 此刻所有在途预留的合计（长连接算「剩多少」时扣掉别人的占用）。
func APIKeyInflight(apiKeyID int) float64 {
	apiKeyQuotaMu.Lock()
	defer apiKeyQuotaMu.Unlock()
	return apiKeyQuotaInflight[apiKeyID] + StatsAPIKeyGet(apiKeyID).BatchReserved
}
