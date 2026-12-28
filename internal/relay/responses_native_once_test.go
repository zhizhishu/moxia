package relay

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// The adapter observes every event even when the client receives native SSE.
// Its synthesized close events must not reopen an already finished native item.
func TestNativeResponsesDeliveredOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, typ := range []string{"tool", "text"} {
		for _, tail := range []string{"clean", "done-alias", "sentinel", "late-fallback", "open-fallback", "project-terminal"} {
			t.Run(typ+"/"+tail, func(t *testing.T) {
				ctx := setupRelayErrorDB(t)
				seed := "once-model"
				p := []string{
					`{"type":"response.created","response":{"id":"resp_once","model":"once-model","status":"in_progress","output":[]}}`,
					`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_once","summary":[]}}`,
					`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_once","summary":[]}}`,
				}
				id := "fc_upstream_once"
				item := `{"id":"fc_upstream_once","type":"function_call","call_id":"call_once","name":"lookup","arguments":"{}","status":"completed"}`
				if typ == "tool" {
					p = append(p,
						`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_upstream_once","type":"function_call","call_id":"call_once","name":"lookup","arguments":"","status":"in_progress"}}`,
						`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_upstream_once","delta":"{}"}`,
						`{"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_upstream_once","arguments":"{}"}`)
				} else {
					id = "msg_upstream_once"
					item = `{"id":"msg_upstream_once","type":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"ok"}]}`
					p = append(p,
						`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_upstream_once","type":"message","role":"assistant","phase":"final_answer","status":"in_progress","content":[]}}`,
						`{"type":"response.output_text.delta","output_index":1,"item_id":"msg_upstream_once","content_index":0,"delta":"ok"}`,
						`{"type":"response.output_text.done","output_index":1,"item_id":"msg_upstream_once","content_index":0,"text":"ok"}`)
				}
				if tail == "open-fallback" {
					p = append(p, `{"type":"response.extra_metadata"}`)
				}
				p = append(p, fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":%s}`, item))
				terminal, extra := "response.completed", ""
				switch tail {
				case "late-fallback":
					p = append(p, `{"type":"response.extra_metadata"}`)
				case "done-alias":
					terminal = "response.done"
				case "project-terminal":
					extra = `,"output_extra":true,"error":{}`
				}
				if tail != "sentinel" {
					p = append(p, fmt.Sprintf(`{"type":%q,"response":{"id":"resp_once","model":"once-model","status":"completed","output":[{"type":"reasoning","id":"rs_once","summary":[]},%s],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}%s}}`, terminal, item, extra))
				}
				p = append(p, "[DONE]")
				body := runNativeResponsesSSE(t, ctx, seed, seed, nil, sseDataLines(p...))
				var closed []string
				var ends, deltas, starts int
				for _, ev := range parseNativeSSE(t, body) {
					if strings.TrimSpace(ev.data) == "[DONE]" {
						continue
					}
					frame := decodeNativeEvent(t, ev.data)
					it, _ := frame["item"].(map[string]any)
					switch frame["type"] {
					case "response.output_item.added", "response.output_item.done":
						if it["type"] == "reasoning" {
							continue
						}
						if frame["type"] == "response.output_item.added" {
							starts++
						} else {
							closed = append(closed, fmt.Sprint(it["id"], "@", frame["output_index"]))
						}
					case "response.completed":
						ends++
						checkOnceSnapshot(t, frame, []string{id}, tail != "sentinel")
					case "response.output_text.delta", "response.function_call_arguments.delta":
						deltas++
						if frame["item_id"] != id || frame["output_index"] != float64(1) {
							t.Errorf("delta changed slots: %v", frame)
						}
					}
				}
				if len(closed) != 1 || closed[0] != id+"@1" || ends != 1 || deltas != 1 || starts != 1 {
					t.Errorf("starts=%d deltas=%d closed=%v completed=%d", starts, deltas, closed, ends)
				}
			})
		}
	}
}

func checkOnceSnapshot(t *testing.T, frame map[string]any, ids []string, withUsage bool) {
	t.Helper()
	resp := frame["response"].(map[string]any)
	var got []string
	for _, value := range resp["output"].([]any) {
		it := value.(map[string]any)
		if it["type"] != "reasoning" {
			got = append(got, fmt.Sprint(it["id"]))
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(ids) {
		t.Errorf("terminal IDs = %v want %v", got, ids)
	}
	if withUsage {
		usage, _ := resp["usage"].(map[string]any)
		if usage["input_tokens"] != float64(7) || usage["output_tokens"] != float64(2) {
			t.Errorf("terminal usage changed: %v", usage)
		}
	}
}

func TestNativeResponsesParallelCallsAndMessagesSurviveFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	p := []string{`{"type":"response.created","response":{"id":"resp_twins","model":"twins","status":"in_progress","output":[]}}`}
	var items, ids []string
	for n, phase := range []string{"commentary", "final_answer"} {
		id := fmt.Sprintf("msg_%d", n)
		item := fmt.Sprintf(`{"id":%q,"type":"message","role":"assistant","phase":%q,"status":"completed","content":[{"type":"output_text","text":"AA"}]}`, id, phase)
		p = append(p,
			fmt.Sprintf(`{"type":"response.output_item.added","output_index":%d,"item":{"id":%q,"type":"message","phase":%q,"content":[]}}`, n, id, phase),
			fmt.Sprintf(`{"type":"response.output_text.delta","output_index":%d,"item_id":%q,"content_index":0,"delta":"A"}`, n, id),
			fmt.Sprintf(`{"type":"response.output_text.delta","output_index":%d,"item_id":%q,"content_index":0,"delta":"A"}`, n, id),
			fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, n, item))
		items, ids = append(items, item), append(ids, id)
	}
	for n := 2; n <= 3; n++ {
		id := fmt.Sprintf("fc_%d", n)
		callID := fmt.Sprintf("call_%d", n)
		p = append(p, fmt.Sprintf(`{"type":"response.output_item.added","output_index":%d,"item":{"type":"function_call","name":"lookup","id":%q,"call_id":%q,"arguments":""}}`, n, id, callID))
		items = append(items, fmt.Sprintf(`{"type":"function_call","id":%q,"call_id":%q,"name":"lookup","arguments":"{}","status":"completed"}`, id, callID))
		ids = append(ids, id)
	}
	for _, n := range []int{3, 2} {
		p = append(p,
			fmt.Sprintf(`{"type":"response.function_call_arguments.delta","output_index":%d,"item_id":%q,"delta":"{}"}`, n, ids[n]),
			fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, n, items[n]))
	}
	p = append(p, `{"type":"response.extra_metadata"}`, fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_twins","model":"twins","status":"completed","output":[%s],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`, strings.Join(items, ",")))
	body := runNativeResponsesSSE(t, ctx, "twins", "twins", nil, sseDataLines(p...))
	counts := map[string]int{}
	var messages, tools, ends int
	for _, event := range parseNativeSSE(t, body) {
		if strings.TrimSpace(event.data) == "[DONE]" {
			continue
		}
		frame := decodeNativeEvent(t, event.data)
		switch frame["type"] {
		case "response.output_text.delta":
			messages++
		case "response.function_call_arguments.delta":
			tools++
		case "response.output_item.done":
			counts[frame["item"].(map[string]any)["id"].(string)]++
		case "response.completed":
			ends++
			checkOnceSnapshot(t, frame, ids, true)
		}
	}
	if messages != 4 || tools != 2 || len(counts) != 4 || ends != 1 {
		t.Fatalf("text deltas=%d tool deltas=%d closed=%v completed=%d", messages, tools, counts, ends)
	}
	for _, id := range ids {
		if counts[id] != 1 {
			t.Errorf("%s closed %d times", id, counts[id])
		}
	}
}
