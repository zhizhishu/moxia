package creative_audit

import (
	"context"
	"encoding/xml"
	"io"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
)

const (
	creativeClaimWindow = 10 * time.Minute // Lane 1 persists first claim + this interval.
	creativeMinWindow   = 15 * time.Second
)

func retryWhen(row *model.ModelAuditCreative, facts relay.CreativeFacts, out op.CreativeOutcome, now, until time.Time) (time.Time, string, bool) {
	if !facts.Sent || facts.Denied || facts.Route.KeyID == 0 || row.RetryCount < 0 || row.RetryCount >= min(2, row.MaxRetries) {
		return time.Time{}, "", false
	}
	reason := facts.Reason
	switch {
	case out.Status == model.CreativeInvalid:
		if !row.AutoRetryInvalid || row.RetryCount != 0 || out.FinishReason != "stop" || out.ArtifactTruncated || out.RawStorageTruncated || out.Raw == "" || out.WaitReason != "invalid_output" {
			return time.Time{}, "", false
		}
		reason = "invalid_output"
	case out.Status != model.CreativeFailed || (reason != "rate_limited" && reason != "network_error" && reason != "upstream_transient") || out.Raw != "" || out.OutputTokens > 0 || out.InputTokens > 0 || out.ReasoningTokens != nil:
		return time.Time{}, "", false
	}
	base := (time.Second << row.RetryCount)
	delay := max(facts.Floor, base+time.Duration(rand.Int64N(int64(base)+1)))
	next := now.Add(delay)
	return next, reason, delay <= 30*time.Second && !until.Before(next.Add(creativeMinWindow))
}

func combineUsage(row *model.ModelAuditCreative, out *op.CreativeOutcome) {
	if row.RetryCount <= 0 {
		return
	}
	out.InputTokens += row.InputTokens
	out.OutputTokens += row.OutputTokens
	if row.ReasoningTokens != nil {
		n := *row.ReasoningTokens
		if out.ReasoningTokens != nil {
			n += *out.ReasoningTokens
		}
		out.ReasoningTokens = &n
	}
}

func creativeTail(raw string) string {
	tail := strings.TrimSpace(raw)
	return strings.TrimSpace(strings.TrimSuffix(tail, "```"))
}

// A previous complete draft before an unfinished final one isn't a result.
// Require an exact closing boundary AND one balanced standalone root at length.
func completeLengthArtifact(raw, content, format string) bool {
	tail := creativeTail(raw)
	if !strings.HasSuffix(tail, content) || (format != "svg" && format != "html") {
		return false
	}
	dec := xml.NewDecoder(strings.NewReader(content))
	roots, depth := 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if strings.ToLower(t.Name.Local) != format {
					return false
				}
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return false
			}
		}
	}
	return depth == 0 && roots == 1
}

// A complete artifact must end the reply; an earlier draft followed by a cut-off
// final block is a fragment, not a finished work.
func completeTailArtifact(raw, content string) bool {
	return content != "" && strings.HasSuffix(creativeTail(raw), content)
}

func safeFinishReason(s string) string {
	switch s {
	case "stop", "length", "content_filter", "tool_calls", "function_call":
		return s
	case "":
		return ""
	default:
		return "other"
	}
}
func responseVisibility(r modelverify.Response) string {
	if r.ContentFromReasoning {
		return ""
	}
	return r.Content
}
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), creativeCleanupTimeout)
}
