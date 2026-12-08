package creative_audit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
)

// Model Ask's response/cancel boundary directly: no real upstream, timing race
// or sender injection. This is the outcome path used immediately after Ask.
func TestResponseEvidenceSurvivesCancellation(t *testing.T) {
	setupCreativeDB(t)
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`
	for _, tc := range []struct {
		name       string
		content    string
		err        error
		callerErr  error
		runErr     error
		usage      modelverify.Usage
		wantStatus string
		wantInput  int
		wantError  string
	}{
		{
			name:    "valid response returned as cancellation becomes visible",
			content: "```svg\n" + svg + "\n```", callerErr: context.Canceled, runErr: context.Canceled,
			usage:      modelverify.Usage{Input: 17, Prompt: 12, Completion: 34, Reasoning: 9, ReasoningReported: true},
			wantStatus: model.CreativeDone, wantInput: 17,
		},
		{
			name:    "partial response plus cancellation error",
			content: "<svg>partial", err: context.Canceled, callerErr: context.Canceled, runErr: context.Canceled,
			usage:      modelverify.Usage{Prompt: 12, Completion: 7, ReasoningReported: true},
			wantStatus: model.CreativeFailed, wantInput: 12, wantError: "不自动重发",
		},
		{
			name:    "partial response plus own timeout",
			content: "<svg>partial", err: context.DeadlineExceeded, runErr: context.DeadlineExceeded,
			usage:      modelverify.Usage{Input: 5, Completion: 3},
			wantStatus: model.CreativeTimeout, wantInput: 5, wantError: "超时",
		},
		{
			name:    "successful invalid response is not replaced by interruption",
			content: "received but not SVG or HTML", callerErr: context.Canceled, runErr: context.Canceled,
			usage:      modelverify.Usage{Prompt: 2, Completion: 6},
			wantStatus: model.CreativeInvalid, wantInput: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := creativeResponseOutcome(modelverify.Response{Content: tc.content, Usage: tc.usage}, tc.err, "high", tc.callerErr, tc.runErr, creativeTimeoutForEffort("high"))
			if out.Status != tc.wantStatus || out.Raw != tc.content || out.InputTokens != tc.wantInput || out.OutputTokens != tc.usage.Completion || out.EffectiveReasoningEffort != "high" {
				t.Fatalf("lost response evidence: %+v", out)
			}
			if tc.usage.ReasoningReported {
				if out.ReasoningTokens == nil || *out.ReasoningTokens != tc.usage.Reasoning {
					t.Fatalf("lost reported reasoning tokens: %+v", out)
				}
			} else if out.ReasoningTokens != nil {
				t.Fatalf("invented reasoning usage: %+v", out)
			}
			if tc.wantError != "" && !strings.Contains(out.Error, tc.wantError) {
				t.Fatalf("error = %q, want %q", out.Error, tc.wantError)
			}
			if tc.wantStatus == model.CreativeDone && (out.Format != "svg" || out.Content != svg || out.Error != "") {
				t.Fatalf("successful paid response replaced by interruption: %+v", out)
			}
			row := model.ModelAuditCreative{RoundID: "response-race", Model: "m", Status: model.CreativeRunning, CreatedAt: time.Now()}
			if err := db.GetDB().Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), creativeCleanupTimeout)
			defer stop()
			if err := op.ModelAuditCreativeFinish(finishCtx, row.ID, out, time.Now()); err != nil {
				t.Fatal(err)
			}
			var got model.ModelAuditCreative
			if err := db.GetDB().First(&got, row.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.Status != out.Status || got.Raw != out.Raw || got.Content != out.Content || got.InputTokens != out.InputTokens || got.OutputTokens != out.OutputTokens || string(got.EffectiveReasoningEffort) != "high" || got.FinishedAt == nil {
				t.Fatalf("evidence not persisted during shutdown: %+v", got)
			}
			if tc.usage.ReasoningReported && (got.ReasoningTokens == nil || *got.ReasoningTokens != tc.usage.Reasoning) {
				t.Fatalf("reasoning evidence not persisted: %+v", got)
			}
		})
	}
}
