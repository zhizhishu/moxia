package relay

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// mergeRealtimeSessionUpdate 走真实路径：session.update 的 session 字段按 JSON 解成
// map 再深合并进累计会话状态（未声明的键是 json 的 null，解出来就是 untyped nil）。
func mergeRealtimeSessionUpdate(t *testing.T, state map[string]any, session string) {
	t.Helper()
	var update map[string]any
	if err := json.Unmarshal([]byte(session), &update); err != nil {
		t.Fatalf("unmarshal session %s: %v", session, err)
	}
	realtimeSessionDeepMerge(state, update)
}

// session.update 里的显式 null 是复位该键：深合并按删除处理，指纹回到"从未设过"。
func TestRealtimeSessionUpdateNullKeyResetsFingerprint(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"instructions":"you are terse"}`)
	if got := string(realtimeSessionCanonical(state)); got != `{"instructions":"you are terse"}` {
		t.Fatalf("precondition: instructions should be tracked, got %s", got)
	}

	mergeRealtimeSessionUpdate(t, state, `{"instructions":null}`)
	if _, tracked := state["instructions"]; tracked {
		t.Fatalf("null must delete the key from session state, got %#v", state)
	}

	neverSet := map[string]any{}
	got, want := realtimeSessionCanonical(state), realtimeSessionCanonical(neverSet)
	if !bytes.Equal(got, want) {
		t.Fatalf("fingerprint after null reset = %q, never-set = %q", got, want)
	}
	if strings.Contains(string(got), "null") {
		t.Fatalf("fingerprint must not carry null: %s", got)
	}
}

// 嵌套 map 里同理：null 删掉的是那一层的键，兄弟键保持原值，指纹不带 "key":null。
func TestRealtimeSessionUpdateNestedNullKeyResetsFingerprint(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"type":"function","function":{"name":"lookup","description":"find things"}}}`)
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"function":{"name":null}}}`)

	neverSet := map[string]any{}
	mergeRealtimeSessionUpdate(t, neverSet, `{"tools":{"type":"function","function":{"description":"find things"}}}`)

	got, want := realtimeSessionCanonical(state), realtimeSessionCanonical(neverSet)
	if !bytes.Equal(got, want) {
		t.Fatalf("nested null reset = %q, never-set = %q", got, want)
	}
	if strings.Contains(string(got), `"name":null`) {
		t.Fatalf("nested null leaked into fingerprint: %s", got)
	}
}

// 父层 map 在 state 里还不存在时也要吃掉这层的 null，不能借整体替换把 null 带进指纹。
func TestRealtimeSessionUpdateNestedNullWithoutPriorParent(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"name":null,"type":"function"}}`)

	neverSet := map[string]any{}
	mergeRealtimeSessionUpdate(t, neverSet, `{"tools":{"type":"function"}}`)

	got, want := realtimeSessionCanonical(state), realtimeSessionCanonical(neverSet)
	if !bytes.Equal(got, want) {
		t.Fatalf("null under a missing parent = %q, never-set = %q", got, want)
	}
}

// 嵌套键全被 null 删光时父键也一起消失：不留 "tools":{} 空壳，指纹与从未设
// tools 完全一致。
func TestRealtimeSessionUpdateNestedNullEmptiesParentKeyGone(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"a":1}}`)
	if _, ok := state["tools"].(map[string]any); !ok {
		t.Fatalf("precondition: tools should be tracked as a map, got %#v", state["tools"])
	}

	mergeRealtimeSessionUpdate(t, state, `{"tools":{"a":null}}`)
	if parent, tracked := state["tools"]; tracked {
		t.Fatalf("emptied nested map must drop the parent key, got %#v", parent)
	}

	neverSet := map[string]any{}
	got, want := realtimeSessionCanonical(state), realtimeSessionCanonical(neverSet)
	if !bytes.Equal(got, want) {
		t.Fatalf("fingerprint after nested full reset = %q, never-set = %q", got, want)
	}
	if strings.Contains(string(got), "tools") {
		t.Fatalf("emptied parent must not reach the fingerprint: %s", got)
	}
}

// 只删掉嵌套的一部分 null 时父键必须留着：兄弟键还在，指纹照旧带 tools。
func TestRealtimeSessionUpdateNestedNullKeepsRemainingSiblings(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"a":1,"b":2}}`)
	mergeRealtimeSessionUpdate(t, state, `{"tools":{"a":null}}`)

	nested, ok := state["tools"].(map[string]any)
	if !ok {
		t.Fatalf("parent key must survive a partial nested reset, got %#v", state["tools"])
	}
	if _, tracked := nested["a"]; tracked {
		t.Fatalf("null must delete the nested key, got %#v", nested)
	}
	if nested["b"] != float64(2) {
		t.Fatalf("untouched sibling must keep its value, got %#v", nested)
	}

	const want = `{"tools":{"b":2}}`
	if got := string(realtimeSessionCanonical(state)); got != want {
		t.Fatalf("fingerprint = %s, want %s", got, want)
	}
}

// 非 null 的部分更新行为不变：未提到的白名单键保持原值，map 递归合并，数组/标量整体替换。
func TestRealtimeSessionUpdateNonNullStaysPartial(t *testing.T) {
	state := map[string]any{}
	mergeRealtimeSessionUpdate(t, state, `{"instructions":"keep me","modalities":["text"],"tools":{"type":"function","function":{"name":"a","description":"d"}}}`)
	// voice 不在白名单里，合并进去但不进指纹。
	mergeRealtimeSessionUpdate(t, state, `{"voice":"eve","modalities":["audio","text"],"tools":{"function":{"name":"b"}}}`)

	if state["instructions"] != "keep me" {
		t.Fatalf("unmentioned key must keep its value, got %#v", state["instructions"])
	}
	nested, ok := state["tools"].(map[string]any)
	if !ok {
		t.Fatalf("tools should stay a map, got %#v", state["tools"])
	}
	fn, ok := nested["function"].(map[string]any)
	if !ok || fn["name"] != "b" || fn["description"] != "d" {
		t.Fatalf("nested partial merge should update name and keep description, got %#v", nested)
	}
	modalities, ok := state["modalities"].([]any)
	if !ok || len(modalities) != 2 || modalities[0] != "audio" || modalities[1] != "text" {
		t.Fatalf("arrays replace as a whole, got %#v", state["modalities"])
	}

	mergeRealtimeSessionUpdate(t, state, `{"instructions":"rewritten"}`)
	if state["instructions"] != "rewritten" {
		t.Fatalf("scalar update should replace the value, got %#v", state["instructions"])
	}

	const want = `{"instructions":"rewritten","modalities":["audio","text"],"tools":{"function":{"description":"d","name":"b"},"type":"function"}}`
	if got := string(realtimeSessionCanonical(state)); got != want {
		t.Fatalf("fingerprint = %s, want %s", got, want)
	}
}
