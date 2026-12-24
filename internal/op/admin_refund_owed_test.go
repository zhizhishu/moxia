package op

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestAdminRefundOwedIncludesJobsWithoutLedgerMovement(t *testing.T) {
	ctx := setupUserTest(t)
	const tiny = 0.000000000000007
	for _, row := range []model.BatchImageJob{
		{OwnerUserID: 21, BatchID: "first", RefundOwedAmount: tiny},
		{OwnerUserID: 21, BatchID: "cleared"},
		{OwnerUserID: 21, BatchID: "second", RefundOwedAmount: 2},
		{OwnerUserID: 22, BatchID: "other", RefundOwedAmount: 3},
	} {
		if err := db.GetDB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		public, err := json.Marshal(row)
		if err != nil || strings.Contains(string(public), "refund_owed_amount") {
			t.Fatal("ordinary batch DTO contains admin-only balance detail")
		}
	}
	first, err := AdminRefundOwedList(ctx, 21, 0, 1)
	if err != nil || len(first.Rows) != 1 || first.Rows[0].BatchID != "second" {
		t.Fatalf("wrong owner/page: %+v %v", first, err)
	}
	cursor, err := strconv.ParseInt(first.NextBefore, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	second, err := AdminRefundOwedList(ctx, 21, cursor, 1)
	if err != nil || len(second.Rows) != 1 || second.Rows[0].BatchID != "first" || second.Rows[0].RefundOwedAmount != tiny || second.NextBefore != "" {
		t.Fatalf("tiny outstanding obligation lost: %+v %v", second, err)
	}
}
