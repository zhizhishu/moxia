package promptrule

import (
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/redteamlab"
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

type V2StartBody struct {
	CaseID         string `json:"case_id"`
	Revision       int    `json:"revision"`
	ChannelID      int    `json:"channel_id"`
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
