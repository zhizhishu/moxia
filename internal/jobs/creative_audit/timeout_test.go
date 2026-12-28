package creative_audit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
)

// Creative（鹈鹕）的档位总超时：max 600s、xhigh 360s，其余 240s。
//
// 三条都要钉住：
//   - 档位映射本身（含空值、未知值与大小写/空白）；
//   - 超时文案里的秒数取本次实际用的那个时长，而不是历史常量 180；
//   - 出图的 context 始终有界：档位与调用方死线取更早者，调用方取消立刻跟随。
//
// 本文件静态编写，未在本机运行（环境约束禁止 go test）。

func TestCreativeTimeoutForEffortTiers(t *testing.T) {
	// 短档：没选档（= 缺省 high）、关思考、中低档、以及任何未知值。
	for _, effort := range []string{"", "off", "low", "medium", "high", "turbo"} {
		if got := creativeTimeoutForEffort(effort); got != 240*time.Second {
			t.Fatalf("creativeTimeoutForEffort(%q) = %s, want 240s", effort, got)
		}
	}
	// 大小写/空白不影响长档和最高档的识别。
	for _, effort := range []string{"xhigh", " XHIGH "} {
		if got := creativeTimeoutForEffort(effort); got != 360*time.Second {
			t.Fatalf("creativeTimeoutForEffort(%q) = %s, want 360s", effort, got)
		}
	}
	for _, effort := range []string{"max", " MaX "} {
		if got := creativeTimeoutForEffort(effort); got != 600*time.Second {
			t.Fatalf("creativeTimeoutForEffort(%q) = %s, want 600s", effort, got)
		}
	}
}

// 超时文案必须报出本次实际用的秒数：240、360 或 600。
// 用中文括号与「秒没出完」的原话——前端原样展示这一句。
func TestCreativeTimeoutMessageUsesTheActualTier(t *testing.T) {
	for effort, want := range map[string]string{
		"high":  "超时（240 秒没出完）",
		"xhigh": "超时（360 秒没出完）",
		"max":   "超时（600 秒没出完）",
	} {
		t.Run(effort, func(t *testing.T) {
			timeout := creativeTimeoutForEffort(effort)
			out := creativeResponseOutcome(
				modelverify.Response{Content: "<svg>partial"},
				context.DeadlineExceeded, effort, nil, context.DeadlineExceeded, timeout,
			)
			if out.Status != model.CreativeTimeout {
				t.Fatalf("status = %q, want %q", out.Status, model.CreativeTimeout)
			}
			if out.Error != want {
				t.Fatalf("error = %q, want %q（必须报本次实际档位，不是写死的旧常量）", out.Error, want)
			}
			if strings.Contains(out.Error, "180") {
				t.Fatalf("error still mentions the retired 180s budget: %q", out.Error)
			}
			// 花钱的证据不许因为判定成超时就被丢掉。
			if out.Raw != "<svg>partial" {
				t.Fatalf("paid raw response lost on timeout: %q", out.Raw)
			}
		})
	}
}

// 已出首段但被档位死线截断的响应是超时，不是成品，也不是「没返回合法 SVG」；
// 只有完整作品恰好赶在死线前结束时才保留成功。
func TestCreativeDeadlineAfterFirstSegmentIsTimeoutNotFragment(t *testing.T) {
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`
	for _, tc := range []struct {
		name, raw, finish, want, wantContent string
	}{
		{"unclosed first segment", "<svg><circle", "", model.CreativeTimeout, ""},
		{"complete draft then partial tail", "```svg\n" + svg + "\n```\n```svg\n<svg><path", "", model.CreativeTimeout, ""},
		{"complete response raced deadline", "```svg\n" + svg + "\n```", "", model.CreativeDone, svg},
		{"content filter wins over deadline", svg, "content_filter", model.CreativeFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := creativeResponseOutcome(
				modelverify.Response{Content: tc.raw, FinishReason: tc.finish},
				nil, "xhigh", nil, context.DeadlineExceeded, creativeTimeoutForEffort("xhigh"),
			)
			if out.Status != tc.want || out.Raw != tc.raw || out.Content != tc.wantContent {
				t.Fatalf("outcome = %+v, want status=%s content=%q", out, tc.want, tc.wantContent)
			}
			if tc.want == model.CreativeTimeout && (out.Error != "超时（360 秒没出完）" || out.WaitReason != "deadline_exceeded") {
				t.Fatalf("timeout metadata = %q/%q", out.Error, out.WaitReason)
			}
		})
	}
}

// assertCreativeRunBound 断言「出图的 context 上限 = 档位与父死线中更早的那个」。
func assertCreativeRunBound(t *testing.T, parent context.Context, effort string, want time.Duration) {
	t.Helper()
	runCtx, cancel := creativeRunContext(parent, creativeTimeoutForEffort(effort))
	deadline, ok := runCtx.Deadline()
	cancel()
	if !ok {
		t.Fatalf("effort=%q: the creative send context must be bounded", effort)
	}
	if got := time.Until(deadline); got > want || got < want-5*time.Second {
		t.Fatalf("effort=%q: bound = %s, want ≈%s（档位与父死线取更早者）", effort, got, want)
	}
}

// 有界 context 不许丢：调用方只有 90s 时，三档都必须按 90s 收。
func TestCreativeRunContextTakesTheEarlierCallerDeadline(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelParent()
	for _, effort := range []string{"high", "xhigh", "max"} {
		assertCreativeRunBound(t, parent, effort, 90*time.Second)
	}
}

// 调用方很有耐心时按档位收：240s / 360s / 600s，而不是无限等。
func TestCreativeRunContextUsesTheTierWhenTheCallerIsPatient(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancelParent()
	for effort, want := range map[string]time.Duration{"high": 240 * time.Second, "xhigh": 360 * time.Second, "max": 600 * time.Second} {
		assertCreativeRunBound(t, parent, effort, want)
	}
}

// 调用方 context 已经取消时，档位 context 必须立刻结束：服务停机/上层取消之后，
// 出图线程不许再等满 240s（也不许因此重发一次再收钱）。
func TestCreativeRunContextFollowsCallerCancellation(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	runCtx, cancel := creativeRunContext(parent, creativeTimeoutForEffort("xhigh"))
	defer cancel()
	cancelParent()
	select {
	case <-runCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("creative send context did not follow the caller cancellation")
	}
}
