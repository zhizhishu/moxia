package handlers

import (
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/op"
)

// worker 对任务行存的超时只按同口径封顶：分词器退役后没有放大加成，
// 现役组合存的值原样生效，脏值/缺值落到缺省值与 300 秒上限。
func TestAuditRunTimeoutKeepsStoredBudget(t *testing.T) {
	active := []behavior.ProbeID{behavior.ProbeLiveness, behavior.ProbeTokenDelta}
	if got := auditRunTimeout(120, active); got != 120*time.Second {
		t.Fatalf("stored value under the cap is used as-is: %v", got)
	}
	if got := auditRunTimeout(999999, active); got != time.Duration(op.AuditMaxTimeoutSeconds)*time.Second {
		t.Fatalf("dirty stored value must be capped at %ds: %v", op.AuditMaxTimeoutSeconds, got)
	}
	if got := auditRunTimeout(0, active); got != time.Duration(op.AuditDefaultTimeoutSeconds)*time.Second {
		t.Fatalf("missing stored timeout should default: %v", got)
	}
	// 退役 ID 透传不解释：不再有放大预算，AuditTimeoutFor 直接透传 base。
	if scaled := op.AuditTimeoutFor([]string{string(behavior.ProbeID("tokenizer_baseline"))}, op.AuditMaxTimeoutSeconds); scaled != op.AuditMaxTimeoutSeconds {
		t.Fatalf("retired probes must not scale timeout: %d", scaled)
	}
	if got := auditRunTimeout(999999, []behavior.ProbeID{behavior.ProbeID("tokenizer_baseline")}); got != time.Duration(op.AuditMaxTimeoutSeconds)*time.Second {
		t.Fatalf("retired probes keep the 300s cap: %v", got)
	}
}
