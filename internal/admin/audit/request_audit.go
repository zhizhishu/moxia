package audit

import (
	"context"
	"strconv"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

func RequestAuditRecords(ctx context.Context, filter op.RequestAuditRecordListFilter) ([]model.RequestAuditRecord, int64, error) {
	records, total, err := op.RequestAuditRecordList(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	items := records
	if items == nil {
		// 空页返回 []，不返回 null：前端 Array 语义一致，不用到处判空。
		items = make([]model.RequestAuditRecord, 0)
	}
	return items, total, nil
}

// ReleaseRequestAuditPolicyBlock releases before reading administrator identity.
// A persistence failure does not undo the release; the caller must report it.
func ReleaseRequestAuditPolicyBlock(ctx context.Context, blockID string, currentAdminID func() int) (bool, error) {
	receipt, released := requestaudit.PolicyReplay.Release(blockID)
	adminID := currentAdminID()
	if released {
		expires := receipt.ExpiresAt
		record := model.RequestAuditRecord{
			UserID:          receipt.UserID,
			APIKeyID:        receipt.APIKeyID,
			Verdict:         "released",
			CostState:       "platform",
			Reason:          "policy block released by administrator user " + strconv.Itoa(adminID),
			PolicyEvent:     model.PolicyEventAdminRelease,
			PolicyBlockID:   receipt.BlockID,
			PolicyExpiresAt: &expires,
			PolicyCategory:  receipt.Category,
			CreatedAt:       time.Now(),
		}
		if err := op.RequestAuditRecordCreate(ctx, record); err != nil {
			// 解除已经生效（进程内那一代已经删掉），但留痕写不进去必须如实报错：
			// 管理员不该以为「点了解除且记了账」。不静默成功。
			return released, err
		}
	}
	return released, nil
}

type RequestAuditCostCards struct {
	Calls            int64   `json:"calls"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	UnpricedCalls    int64   `json:"unpriced_calls"`
	Cost             float64 `json:"cost"`
	DecisionsCost    float64 `json:"decisions_cost"`
	ReplyGuardBlocks int64   `json:"reply_guard_blocks"`
	Blocked          int64   `json:"blocked"`
	Warned           int64   `json:"warned"`
}

type RequestAuditCostResponse struct {
	op.RequestAuditCostReport
	Cards RequestAuditCostCards `json:"cards"`
}

func RequestAuditCost(ctx context.Context, days int) (RequestAuditCostResponse, error) {
	report, err := op.RequestAuditCosts(ctx, days)
	if err != nil {
		return RequestAuditCostResponse{}, err
	}
	cards := RequestAuditCostCards{}
	for _, row := range report.Rows {
		cards.Calls += row.Calls
		cards.InputTokens += row.InputTokens
		cards.OutputTokens += row.OutputTokens
		cards.Cost += row.Cost
		cards.DecisionsCost += row.DecisionsCost
		cards.ReplyGuardBlocks += row.ReplyGuardBlocks
		cards.UnpricedCalls += row.UnpricedCalls
		cards.Blocked += row.Blocked
		cards.Warned += row.Warned
	}
	return RequestAuditCostResponse{RequestAuditCostReport: report, Cards: cards}, nil
}
