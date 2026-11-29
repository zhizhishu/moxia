package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
)

func TestRequestAuditRelaySendsImageBeyond24KiBToModeration(t *testing.T) {
	const sampleLimit = 24 << 10
	const imageURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGOora39DwAFaQJ35L9sOAAAAABJRU5ErkJggg=="
	text := "fixture image description " + strings.Repeat("neutral padding ", 1600)
	tests := []struct {
		name     string
		path     string
		protocol inbound.InboundType
		body     string
	}{
		{
			name: "chat", path: "/v1/chat/completions", protocol: inbound.InboundTypeOpenAIChat,
			body: auditRelayChatBody(fmt.Sprintf(`[{"type":"text","text":%q},{"type":"image_url","image_url":{"url":%q}}]`, text, imageURL)),
		},
		{
			name: "responses", path: "/v1/responses", protocol: inbound.InboundTypeOpenAIResponse,
			body: fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":[{"type":"input_text","text":%q},{"type":"input_image","image_url":%q}]}]}`, auditRelayBusinessModel, text, imageURL),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if offset := strings.Index(tc.body, imageURL); offset < sampleLimit {
				t.Fatalf("fixture image starts at byte %d, want it beyond %d", offset, sampleLimit)
			}
			f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
			f.addBusiness(t, http.StatusOK)
			f.run(t, tc.path, tc.protocol, tc.body, http.StatusOK)
			f.assertCalls(t, [3]int32{1, 1, 1})

			rows, _, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
			if err != nil || len(rows) != 3 || rows[0].Method != requestaudit.MethodDecisions || rows[0].InputTokens != sampleLimit/4 {
				t.Fatalf("decision record must count the dispatched 24 KiB sample: rows=%d error=%v", len(rows), err)
			}

			var parts []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			}
			input := f.openaiInput.Load()
			if input == nil {
				t.Fatal("fake moderation upstream did not receive an input")
			}
			if err := json.Unmarshal(*input, &parts); err != nil {
				t.Fatalf("moderation input is not structured; expected the image beyond byte %d: %v", sampleLimit, err)
			}
			hasText, hasImage := false, false
			for _, p := range parts {
				hasText = hasText || (p.Type == "text" && strings.Contains(p.Text, "fixture image description"))
				hasImage = hasImage || (p.Type == "image_url" && p.ImageURL.URL == imageURL)
			}
			if !hasText || !hasImage {
				t.Errorf("structured moderation input contains text=%t, exact image=%t; want both", hasText, hasImage)
			}
		})
	}
}

func TestRequestAuditRelayPersistsMissingModerationScoreAsUncovered(t *testing.T) {
	const missingScore = `{"results":[{"flagged":false,"categories":{"hate":false},"category_scores":{}}]}`
	f := newAuditRelayFixture(t, auditRelayModerationReply(missingScore), 0.1)
	f.addBusiness(t, http.StatusOK)
	f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, auditRelayChatBody(`"fixture coverage request"`), http.StatusOK)
	f.assertCalls(t, [3]int32{1, 1, 1})

	rows, total, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || total != 3 {
		t.Fatalf("audit records: got %d rows (%v), want 3", total, err)
	}
	for _, row := range rows {
		if row.Method != requestaudit.MethodOpenAI {
			continue
		}
		// The only configured category had no score. Persist it as uncovered
		// even though the OpenAI request was made and other methods passed.
		persisted, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if !row.Called || (row.Verdict != "uncovered" && row.Verdict != "unaudited") || !strings.Contains(string(persisted), "hate") {
			t.Errorf("persisted OpenAI record: called=%t, verdict=%q, reason=%q; want a called, uncovered record identifying the missing hate score", row.Called, row.Verdict, row.Reason)
		}
		return
	}
	t.Fatal("no OpenAI audit record was persisted")
}

func TestRequestAuditRelayCountsBlockWithUncoveredCategory(t *testing.T) {
	const defaultCategoryHit = `{"results":[{"flagged":true,"categories":{"violence":true},"category_scores":{}}]}`
	f := newAuditRelayFixture(t, auditRelayModerationReply(defaultCategoryHit), 0.1)
	f.addBusiness(t, http.StatusOK)
	f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, auditRelayChatBody(`"fixture uncovered block"`), http.StatusBadRequest)
	f.assertCalls(t, [3]int32{1, 0, 0})
	assertAuditRelayRecords(t, auditRelayRecord{requestaudit.MethodLocal, "pass", false}, auditRelayRecord{requestaudit.MethodOpenAI, "block", true})

	rows, _, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("audit records: got %d rows (%v), want 2", len(rows), err)
	}
	if row := rows[0]; !strings.Contains(row.Reason, "uncovered") || !strings.Contains(row.Reason, "hate") || row.Categories != "violence" {
		t.Fatalf("expected both the uncovered hate score and the violence hit: reason=%q categories=%q", row.Reason, row.Categories)
	}
	days, err := op.RequestAuditCostByDay(t.Context(), 1)
	if err != nil || len(days) != 1 || days[0].Blocked != 1 || days[0].OpenAICalls != 1 {
		t.Fatalf("daily totals must include the uncovered block and its call: %+v (%v)", days, err)
	}
}
