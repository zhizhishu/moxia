package openai

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

type lane4Track struct {
	slot, nameAt, idAt int
	name, id, args     string
	custom             bool
	chunks             [4]string
}

func TestPropertyLane4ResponseSlots(t *testing.T) {
	var witnesses [6]int // concurrent tools, late id, late name, nameless direct close, incomplete, failed
	for seed := uint64(1); seed <= 8; seed++ {
		r := rand.New(rand.NewPCG(seed, 402))
		for n := 0; n < 128; n++ {
			t.Run(fmt.Sprintf("%d/%d", seed, n), func(t *testing.T) {
				lane4ReplaySlots(t, r, n, &witnesses)
			})
		}
	}
	for j, count := range witnesses {
		if count == 0 {
			t.Fatalf("missing slot witness %d: %v", j, witnesses)
		}
	}
}

func lane4ReplaySlots(t *testing.T, r *rand.Rand, n int, witnesses *[6]int) {
	t.Helper()
	in := &ResponseInbound{}
	var raw strings.Builder
	feed := func(chunk *model.InternalLLMResponse) []byte {
		chunk.ID, chunk.Model, chunk.Created = "synthetic", "fixture-model", 1
		b, err := in.TransformStream(t.Context(), chunk)
		if err != nil {
			t.Fatal(err)
		}
		raw.Write(b)
		return b
	}
	delta := func(msg *model.Message) []byte {
		return feed(&model.InternalLLMResponse{Choices: []model.Choice{{Delta: msg}}})
	}
	k := 2 + r.IntN(3)
	openOrder := r.Perm(k)
	tracks := make([]lane4Track, k)
	send := func(x lane4Track, phase int) {
		tc := model.ToolCall{Index: x.slot, Type: "function", Function: model.FunctionCall{Arguments: x.chunks[phase]}}
		if x.custom {
			tc.Type = model.ToolCallTypeCustom
		}
		if phase == x.idAt {
			tc.ID = x.id
		}
		if phase == x.nameAt {
			tc.Function.Name = x.name
		}
		frame := delta(&model.Message{ToolCalls: []model.ToolCall{tc}})
		announced := 0
		for _, ev := range parseResponsesStreamEvents(t, string(frame)) {
			if ev.Type == "response.output_item.done" && ev.Item != nil &&
				(ev.Item.Type == "function_call" || ev.Item.Type == "custom_tool_call") {
				t.Fatalf("slot %d phase %d prematurely closed a tool", x.slot, phase)
			}
			if ev.Type == "response.output_item.added" {
				announced++
				if ev.Item == nil || ev.Item.Name != x.name || (x.idAt >= 0 && x.idAt <= phase && ev.Item.CallID != x.id) {
					t.Fatalf("slot %d phase %d announced wrong name or pairing id", x.slot, phase)
				}
			}
		}
		if (phase == x.nameAt && announced != 1) || (phase != x.nameAt && announced != 0) {
			t.Fatalf("slot %d phase %d announcements=%d want only at %d", x.slot, phase, announced, x.nameAt)
		}
	}
	for pos, slot := range openOrder {
		x := lane4Track{slot: slot, nameAt: []int{0, 2, -1}[(pos+n)%3], idAt: []int{0, 2, -1}[(n+2*pos)%3],
			name: fmt.Sprintf("tool%d", slot), id: fmt.Sprintf("call_fixture%d", slot), custom: (n+pos)%4 == 0}
		if n%8 == 0 && pos < 2 {
			x.nameAt = 0
		}
		if x.custom {
			x.args = fmt.Sprintf("shape %d/%d", slot, r.IntN(99999))
		} else {
			x.args = fmt.Sprintf("{\"slot\":%d,\"v\":%d}", slot, r.IntN(99999))
		}
		split := 1 + r.IntN(len(x.args)-1)
		x.chunks = [4]string{x.args[:split], "", x.args[split : len(x.args)-1], x.args[len(x.args)-1:]}
		tracks[pos] = x
		send(x, 0)
	}
	reasons := []string{fmt.Sprintf("one %d", r.Uint64()), fmt.Sprintf("two %d", r.Uint64())}
	sigs := []string{"fixture-tag-one", "fixture-tag-two"}
	body := fmt.Sprintf("body %d", r.Uint64())
	reason := func(j int) {
		delta(&model.Message{ReasoningContent: &reasons[j]})
		delta(&model.Message{ReasoningSignature: &sigs[j]})
	}
	reason(0)
	delta(&model.Message{Content: model.MessageContent{Content: &body}})
	for _, pos := range r.Perm(k) {
		send(tracks[pos], 1)
	}
	stale := "closed-block-tag"
	delta(&model.Message{ReasoningSignature: &stale})
	reason(1)
	// Pick any unfinished track; its own fragments always retain their order.
	pending := r.Perm(k)
	phase := make([]int, k)
	for len(pending) != 0 {
		j := r.IntN(len(pending))
		pos := pending[j]
		send(tracks[pos], 2+phase[pos])
		phase[pos]++
		if phase[pos] == 2 {
			pending = append(pending[:j], pending[j+1:]...)
		}
	}
	closePath := n % 5
	status := "completed"
	if closePath != 0 {
		finish := "tool_calls"
		if closePath == 3 {
			finish, status = "length", "incomplete"
		} else if closePath == 4 {
			finish, status = "error", "failed"
		}
		feed(&model.InternalLLMResponse{Choices: []model.Choice{{FinishReason: &finish}}})
		if closePath == 2 || closePath == 4 {
			feed(&model.InternalLLMResponse{Usage: &model.Usage{TotalTokens: 1}})
		}
	}
	feed(&model.InternalLLMResponse{Object: "[DONE]"})
	const marker = "data: [DONE]\n\n"
	if !strings.HasSuffix(raw.String(), marker) || strings.Count(raw.String(), marker) != 1 {
		t.Fatal("transport terminator misplaced or repeated")
	}
	events := parseResponsesStreamEvents(t, raw.String())
	assertResponsesStreamItemLifecycle(t, events)
	byID := map[string]int{}
	done := map[int]ResponsesItem{}
	parts := map[int]string{}
	argDone := map[int]int{}
	openTools, terminals := 0, 0
	for step, ev := range events {
		idx := -1
		if ev.OutputIndex != nil {
			idx = *ev.OutputIndex
		}
		if ev.ItemID != nil {
			bound, ok := byID[*ev.ItemID]
			if !ok || idx != bound {
				t.Fatalf("event %d changed item binding", step)
			}
		}
		switch ev.Type {
		case "response.output_item.added":
			if idx < 0 || idx >= k+3 {
				t.Fatalf("event %d output index %d", step, idx)
			}
			byID[ev.Item.ID] = idx
			if idx < k {
				openTools++
			} else if ev.Item.Type == "reasoning" && openTools >= 2 {
				witnesses[0]++
			}
		case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta",
			"response.reasoning_summary_text.delta", "response.output_text.delta":
			parts[idx] += ev.Delta
		case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
			if idx < 0 || idx >= k || (tracks[idx].custom && ev.Input != tracks[idx].args) ||
				(!tracks[idx].custom && ev.Arguments != tracks[idx].args) {
				t.Fatalf("event %d wrong tool argument terminator", step)
			}
			argDone[idx]++
		case "response.output_item.done":
			if old, exists := done[idx]; exists || byID[ev.Item.ID] != idx {
				t.Fatalf("event %d reused or moved index %d (old id=%s)", step, idx, old.ID)
			}
			done[idx] = *ev.Item
			if idx >= k {
				continue
			}
			x := tracks[idx]
			openTools--
			name := x.name
			if x.nameAt < 0 {
				name = ""
			}
			payload, wantType := ev.Item.Arguments, "function_call"
			if x.custom {
				payload, wantType = ev.Item.Input, "custom_tool_call"
			}
			if ev.Item.Type != wantType || payload == nil || *payload != x.args || parts[idx] != x.args || argDone[idx] != 1 ||
				ev.Item.Name != name || ev.Item.CallID == "" || ev.Item.CallID == ev.Item.ID ||
				(x.idAt >= 0 && ev.Item.CallID != x.id) {
				t.Fatalf("event %d tool slot %d failed identity, delta, or done contract", step, x.slot)
			}
			if x.idAt > 0 {
				witnesses[1]++
			}
			if x.nameAt > 0 {
				witnesses[2]++
			}
			if closePath == 0 && x.nameAt < 0 {
				witnesses[3]++
			}
		case "response.completed", "response.incomplete", "response.failed":
			terminals++
			if ev.Type != "response."+status || ev.Response == nil || ev.Response.Status == nil ||
				*ev.Response.Status != status || len(ev.Response.Output) != k+3 || len(done) != k+3 || step != len(events)-1 {
				t.Fatalf("event %d wrong or partial terminal (want %s, %d outputs)", step, status, k+3)
			}
			for j, item := range ev.Response.Output {
				if !reflect.DeepEqual(item, done[j]) {
					t.Fatalf("event %d terminal output[%d] differs from done", step, j)
				}
			}
			if status == "incomplete" {
				witnesses[4]++
			} else if status == "failed" {
				witnesses[5]++
			}
		}
	}
	if terminals != 1 || openTools != 0 {
		t.Fatalf("terminals=%d openTools=%d", terminals, openTools)
	}
	for j, idx := range []int{k, k + 2} {
		item := done[idx]
		if item.Type != "reasoning" || parts[idx] != reasons[j] || len(item.Summary) != 1 ||
			item.Summary[0].Text != reasons[j] || item.EncryptedContent == nil {
			t.Fatalf("reasoning[%d] lost text or tag", j)
		}
		if bare, ok := claudeEchoReasoningSignature(*item.EncryptedContent); !ok || bare != sigs[j] {
			t.Fatalf("reasoning[%d] tag mismatch", j)
		}
	}
	msg := done[k+1]
	if msg.Type != "message" || parts[k+1] != body || msg.Content == nil || len(msg.Content.Items) != 1 ||
		msg.Content.Items[0].Text == nil || *msg.Content.Items[0].Text != body {
		t.Fatal("message did not survive reasoning/tool interleave")
	}
}
