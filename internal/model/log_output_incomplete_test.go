package model

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// 只认「最终选中的那条成功尝试」。这条规则必须与 relay.finalChannel 的倒序扫描一致,
// 否则竞速输家 / 早先一条被标记的尝试会把整行标成输出不完整。
func TestRelayLogOutputIncompleteUsesFinalSelectedSuccess(t *testing.T) {
	marked := ChannelAttempt{ChannelID: 2, Status: AttemptSuccess, OutputIncompleteReason: RelayLogOutputIncompleteUpstreamMissingTerminal}
	clean := ChannelAttempt{ChannelID: 3, Status: AttemptSuccess}
	failedMarked := ChannelAttempt{ChannelID: 4, Status: AttemptFailed, Msg: "upstream 500", OutputIncompleteReason: RelayLogOutputIncompleteUpstreamMissingTerminal}
	skippedMarked := ChannelAttempt{ChannelID: 5, Status: AttemptSkipped, OutputIncompleteReason: RelayLogOutputIncompleteUpstreamMissingTerminal}
	racedOutMarked := ChannelAttempt{ChannelID: 6, Status: AttemptFailed, Msg: AttemptMsgRacedOut, OutputIncompleteReason: RelayLogOutputIncompleteUpstreamMissingTerminal}
	unknownReason := ChannelAttempt{ChannelID: 7, Status: AttemptSuccess, OutputIncompleteReason: "some_future_reason"}

	cases := []struct {
		name     string
		attempts []ChannelAttempt
		want     bool
	}{
		{"empty", nil, false},
		{"clean single success", []ChannelAttempt{clean}, false},
		{"marked single success", []ChannelAttempt{marked}, true},
		{"marked failed attempt is not success", []ChannelAttempt{failedMarked}, false},
		{"marked skipped attempt is not success", []ChannelAttempt{skippedMarked}, false},
		{"marked raced-out loser only", []ChannelAttempt{racedOutMarked}, false},
		{"marked then clean success (final wins)", []ChannelAttempt{marked, clean}, false},
		{"marked failed then clean success", []ChannelAttempt{failedMarked, clean}, false},
		{"raced-out marked next to clean winner", []ChannelAttempt{racedOutMarked, clean}, false},
		{"raced-out marked next to marked winner", []ChannelAttempt{racedOutMarked, marked}, true},
		{"unknown reason is ignored", []ChannelAttempt{unknownReason}, false},
		{"marked success then later failure", []ChannelAttempt{marked, failedMarked}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RelayLogOutputIncomplete(tc.attempts); got != tc.want {
				t.Fatalf("RelayLogOutputIncomplete(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// 没有任何 output_incomplete 列: 标记只活在被序列化的 attempts JSON 里, 读回时由
// AfterFind 重算。这条用例就是「落库 → 读回」的无数据库替身。
func TestRelayLogOutputIncompleteSurvivesAttemptsJSONReload(t *testing.T) {
	persisted := RelayLog{
		ID:   4242,
		Time: 1_800_000_000,
		Attempts: []ChannelAttempt{
			{ChannelID: 1, Status: AttemptFailed, Msg: "upstream 500"},
			{ChannelID: 2, Status: AttemptSuccess, OutputIncompleteReason: RelayLogOutputIncompleteUpstreamMissingTerminal},
		},
		TotalAttempts: 2,
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		t.Fatalf("marshal relay log: %v", err)
	}
	if !strings.Contains(string(raw), `"output_incomplete_reason":"upstream_missing_terminal"`) {
		t.Fatalf("the mark must live in the attempts JSON, got %s", raw)
	}
	if strings.Contains(string(raw), `"output_incomplete":true`) {
		t.Fatalf("an underived row must not pretend to be flagged: %s", raw)
	}

	var hydrated RelayLog
	if err := json.Unmarshal(raw, &hydrated); err != nil {
		t.Fatalf("unmarshal relay log: %v", err)
	}
	if hydrated.OutputIncomplete {
		t.Fatalf("the boolean is derived, never transported: %#v", hydrated.OutputIncomplete)
	}
	if err := hydrated.AfterFind(nil); err != nil {
		t.Fatalf("AfterFind: %v", err)
	}
	if !hydrated.OutputIncomplete {
		t.Fatalf("AfterFind must re-derive the flag from the persisted attempts, got attempts=%#v", hydrated.Attempts)
	}
	if len(hydrated.Attempts) != 2 || hydrated.Attempts[1].OutputIncompleteReason != RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("the per-attempt reason must round-trip verbatim, got %#v", hydrated.Attempts)
	}
	if hydrated.Attempts[1].Status != AttemptSuccess {
		t.Fatalf("the mark must not change the attempt status, got %q", hydrated.Attempts[1].Status)
	}

	// 用户摘要路径只看得到这个中性布尔量。
	summary := RelayLogUserSummary{OutputIncomplete: hydrated.OutputIncomplete}
	if !summary.OutputIncomplete {
		t.Fatalf("the summary must be able to carry the flag")
	}
}

// 契约: 这个字段永不建列。有列就等于新增 schema, 与「不新增列/不迁移」相冲突。
func TestRelayLogOutputIncompleteHasNoDBColumn(t *testing.T) {
	field, ok := reflect.TypeOf(RelayLog{}).FieldByName("OutputIncomplete")
	if !ok {
		t.Fatal("RelayLog.OutputIncomplete is required for the summary path")
	}
	if tag := field.Tag.Get("gorm"); tag != "-" {
		t.Fatalf(`RelayLog.OutputIncomplete must be gorm:"-", got %q`, tag)
	}
	if tag := field.Tag.Get("json"); tag != "output_incomplete,omitempty" {
		t.Fatalf("unexpected json tag %q", tag)
	}
	reason, ok := reflect.TypeOf(ChannelAttempt{}).FieldByName("OutputIncompleteReason")
	if !ok {
		t.Fatal("ChannelAttempt.OutputIncompleteReason is required")
	}
	if tag := reason.Tag.Get("json"); tag != "output_incomplete_reason,omitempty" {
		t.Fatalf("unexpected json tag %q", tag)
	}
}

// 「最终成功的那条尝试」只能有一份选取口径：relay.finalChannel（渠道名/渠道聚合）
// 与「用量口径钉在哪条尝试上」必须落在同一条上。这里把弃权的几种形态钉住：末尾的
// 竞速输家、闸门/熔断跳过、没有渠道号的行都不得把赢家顶掉，失败也不得顶掉成功。
func TestRelayLogFinalSuccessAttemptIndex(t *testing.T) {
	win := ChannelAttempt{ChannelID: 7, ChannelName: "win", Status: AttemptSuccess}
	racedOut := ChannelAttempt{ChannelID: 8, Status: AttemptFailed, Msg: AttemptMsgRacedOut}
	skipped := ChannelAttempt{ChannelID: 9, Status: AttemptSkipped}
	circuitBreak := ChannelAttempt{ChannelID: 10, Status: AttemptCircuitBreak}
	failed := ChannelAttempt{ChannelID: 11, Status: AttemptFailed, Msg: "upstream 500"}
	noChannelSuccess := ChannelAttempt{ChannelID: 0, Status: AttemptSuccess}

	cases := []struct {
		name     string
		attempts []ChannelAttempt
		wantIdx  int
		wantOK   bool
	}{
		{"empty", nil, 0, false},
		{"single success", []ChannelAttempt{win}, 0, true},
		{"raced-out loser trails winner", []ChannelAttempt{win, racedOut}, 0, true},
		{"skip trails winner", []ChannelAttempt{win, skipped}, 0, true},
		{"raced-out and skips trail winner", []ChannelAttempt{failed, win, racedOut, skipped, circuitBreak}, 1, true},
		{"success then failure", []ChannelAttempt{win, failed}, 0, true},
		{"failure only", []ChannelAttempt{failed}, 0, false},
		{"skips only", []ChannelAttempt{skipped, circuitBreak}, 0, false},
		{"raced-out loser only", []ChannelAttempt{racedOut}, 0, false},
		{"success without channel id does not count", []ChannelAttempt{noChannelSuccess}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]ChannelAttempt(nil), tc.attempts...)
			idx, ok := RelayLogFinalSuccessAttemptIndex(tc.attempts)
			if ok != tc.wantOK || (ok && idx != tc.wantIdx) {
				t.Fatalf("index = (%d,%v), want (%d,%v)", idx, ok, tc.wantIdx, tc.wantOK)
			}
			// 只读: 选取不得排序/乱改调用方切片。
			for i := range before {
				if before[i] != tc.attempts[i] {
					t.Fatalf("attempts mutated at %d: %#v -> %#v", i, before[i], tc.attempts[i])
				}
			}
		})
	}
}

// 用量口径的三态必须真的存得住：字段缺失 = 不知道（旧行），false 和 true 各自是一个
// 独立的事実。用 omitempty 的指针就是为了这个——false 不能被当成“没写”掉掉。
func TestChannelAttemptReasoningTokensSeparateJSONRoundTrip(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantNil   bool
		wantValue bool
	}{
		{"absent stays nil (legacy row)", `{"channel_id":1,"channel_name":"a","status":"success"}`, true, false},
		{"explicit false survives", `{"channel_id":1,"channel_name":"a","status":"success","reasoning_tokens_separate":false}`, false, false},
		{"explicit true survives", `{"channel_id":1,"channel_name":"a","status":"success","reasoning_tokens_separate":true}`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempt ChannelAttempt
			if err := json.Unmarshal([]byte(tc.raw), &attempt); err != nil {
				t.Fatalf("unmarshal attempt: %v", err)
			}
			if (attempt.ReasoningTokensSeparate == nil) != tc.wantNil {
				t.Fatalf("nil = %v, want %v (raw %s)", attempt.ReasoningTokensSeparate == nil, tc.wantNil, tc.raw)
			}
			if !tc.wantNil && *attempt.ReasoningTokensSeparate != tc.wantValue {
				t.Fatalf("value = %v, want %v", *attempt.ReasoningTokensSeparate, tc.wantValue)
			}

			// 重编码后再读一遍：nil 不得变成 false，false 不得被 omitempty 丢掉。
			row := RelayLog{ID: 1, Time: 1, Attempts: []ChannelAttempt{attempt}}
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal relay log: %v", err)
			}
			if tc.wantNil && strings.Contains(string(raw), "reasoning_tokens_separate") {
				t.Fatalf("nil must not be persisted as a value: %s", raw)
			}
			if !tc.wantNil && !strings.Contains(string(raw), `"reasoning_tokens_separate":`+strconv.FormatBool(tc.wantValue)) {
				t.Fatalf("explicit %v must round-trip: %s", tc.wantValue, raw)
			}
			var hydrated RelayLog
			if err := json.Unmarshal(raw, &hydrated); err != nil {
				t.Fatalf("unmarshal relay log: %v", err)
			}
			if len(hydrated.Attempts) != 1 {
				t.Fatalf("attempts lost: %s", raw)
			}
			got := hydrated.Attempts[0].ReasoningTokensSeparate
			if (got == nil) != tc.wantNil {
				t.Fatalf("round-trip nil = %v, want %v", got == nil, tc.wantNil)
			}
			if !tc.wantNil && *got != tc.wantValue {
				t.Fatalf("round-trip value = %v, want %v", *got, tc.wantValue)
			}
			// 只观测, 不改判定: 两个状态都不影响输出完整性推导。
			if RelayLogOutputIncomplete(hydrated.Attempts) {
				t.Fatal("provenance must not fabricate an output-incomplete verdict")
			}
		})
	}
}
