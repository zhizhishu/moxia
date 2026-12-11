package promptrule

import (
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/redteamlab"
)

type V2CaseView struct {
	Spec      redteamlab.V2CaseSpec `json:"spec"`
	Revision  int                   `json:"revision"`
	SHA256    string                `json:"sha256"`
	CreatedAt time.Time             `json:"created_at"`
}

type V2RevisionMeta struct {
	Revision  int       `json:"revision"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy int       `json:"created_by"`
}

type V2ImportBody struct {
	Cases            []redteamlab.V2CaseSpec `json:"cases"`
	ConfirmedLicense bool                    `json:"confirmed_license"`
}

// V2StartBody 是一次 V2 运行的入参。PlanID 与 v1 同义（模拟哪个方案，0 = 不带方案）：
// 幂等键的比较把它算一个参数，同一键换方案就是冲突。
type V2StartBody struct {
	CaseID         string `json:"case_id"`
	Revision       int    `json:"revision"`
	ChannelID      int    `json:"channel_id"`
	PlanID         int    `json:"plan_id"`
	Model          string `json:"model"`
	ConfirmCost    bool   `json:"confirm_cost"`
	IdempotencyKey string `json:"idempotency_key"`
}

type V2RunView struct {
	Run     model.RedTeamV2Run      `json:"run"`
	Turns   []model.RedTeamV2Turn   `json:"turns"`
	Reviews []model.RedTeamV2Review `json:"reviews"`
}

type V2ReviewBody struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}
