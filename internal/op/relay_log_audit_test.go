package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestLocalAuditExcludedFromModelHealth(t *testing.T) {
	for _, row := range []model.RelayLog{
		{ErrorCode: model.RelayLogErrorCodeRequestAuditBlocked},
		{ErrorStrategy: "local_request_audit;reason=local:fixture;upstream_forwarded=false"},
	} {
		if !relayLogExcludedFromModelTelemetry(row) {
			t.Fatalf("counted local refusal: %+v", row)
		}
	}
}
