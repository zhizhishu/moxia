package model_audit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/modeltest"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
)

const (
	hlwyClassInvalidAnswer = "invalid_answer"
	hlwyClassRejected      = "rejected"
	hlwyClassUnreachable   = "unreachable"
)

func hlwyClassifyStatus(status int) (string, string) {
	switch {
	case status >= 200 && status < 300:
		return hlwyClassInvalidAnswer, ""
	case status >= 400 && status < 500:
		switch status {
		case 400, 401, 403, 404, 422, 429:
			return hlwyClassRejected, fmt.Sprintf("http_%d", status)
		default:
			return hlwyClassRejected, op.HlwyStopRequestRejected
		}
	default:
		return hlwyClassUnreachable, ""
	}
}

// HlwyGateBusyWait distinguishes minute-bucket RPM from short concurrency waits.
func HlwyGateBusyWait(channelID, rpmLimit int) time.Duration {
	if rpmLimit > 0 && balancer.ChannelGateCurrentRPM(channelID) >= rpmLimit {
		return modeltest.ChannelGateBusyWait()
	}
	return time.Second
}

func (w *Worker) hlwyAskWithGateRetry(ctx context.Context, sender modelverify.Sender, jobID int64, channelID, rpmLimit int) (modelverify.Response, error) {
	for {
		sampleCtx, cancel := context.WithTimeout(ctx, op.HlwySampleTimeout)
		resp, err := sender.Ask(sampleCtx, modelverify.Ask{Prompt: numberdist.Prompt})
		cancel()
		if err == nil || !modeltest.IsChannelGateBusy(err) {
			return resp, err
		}
		// Local rejection sent nothing. Poll cancellation every 200ms while waiting,
		// including a final check before retrying. Real upstream 429 never retries.
		if !modeltest.WaitChannelGateRoomFor(ctx, w.deps.HlwyGateBusyWait(channelID, rpmLimit), func() bool { return op.HlwyJobCanceled(jobID) }) {
			return modelverify.Response{}, err
		}
	}
}

// SampleHlwyOnce returns outcome, sanitized fatal reason and input/output usage.
// Upstream error bodies must never enter persisted reports or user-facing errors.
func (w *Worker) SampleHlwyOnce(ctx context.Context, sender modelverify.Sender, jobID int64, channelID, rpmLimit int) (op.HlwySlotOutcome, string, int, int) {
	resp, err := w.hlwyAskWithGateRetry(ctx, sender, jobID, channelID, rpmLimit)
	if err != nil {
		if modeltest.IsChannelGateBusy(err) {
			return op.HlwySlotOutcome{Result: op.HlwySlotFailed}, "", 0, 0
		}
		var status *modelverify.UpstreamStatusError
		if errors.As(err, &status) {
			class, code := hlwyClassifyStatus(status.Status)
			if class == hlwyClassInvalidAnswer {
				return op.HlwySlotOutcome{Result: op.HlwySlotInvalid}, "", 0, 0
			}
			if class == hlwyClassRejected {
				return op.HlwySlotOutcome{Result: op.HlwySlotFailed, StopReason: code}, code, 0, 0
			}
		}
		return op.HlwySlotOutcome{Result: op.HlwySlotFailed}, "", 0, 0
	}
	// Visible body only. Reasoning fallback is invalid evidence, but usage and
	// truncation still count; invalid answers never trigger replacement samples.
	out := op.HlwySlotOutcome{Result: op.HlwySlotInvalid, Truncated: hlwyTruncated(resp.FinishReason)}
	if !resp.ContentFromReasoning {
		if parsed := numberdist.Parse(resp.Content); parsed.Valid {
			out.Result = op.HlwySlotValid
			out.Number = parsed.Number
			out.StrictInteger = parsed.StrictInteger
		}
	}
	usageInput := resp.Usage.Input
	if usageInput == 0 {
		usageInput = resp.Usage.Prompt
	}
	return out, "", usageInput, resp.Usage.Completion
}

func hlwyTruncated(finishReason string) bool {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens":
		return true
	default:
		return false
	}
}
