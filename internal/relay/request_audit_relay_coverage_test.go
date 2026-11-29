package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/bodycache"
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

func TestRequestAuditImagesEditDispatchesMultipartImage(t *testing.T) {
	const image = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGOora39DwAFaQJ35L9sOAAAAABJRU5ErkJggg=="
	png, err := base64.StdEncoding.DecodeString(image)
	if err != nil {
		t.Fatal(err)
	}
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayBlock), 0.1)
	f.addBusiness(t, http.StatusOK)
	rawConfig, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(rawConfig))

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("model", auditRelayBusinessModel); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("prompt", "edit this fixture image"); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("image[]", "fixture.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(png); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	rec, c := newPathTestGin(http.MethodPost, "/v1/images/edits", body.String())
	c.Request.Header.Set("Content-Type", form.FormDataContentType())
	ImagesHandler("/images/edits", c)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), requestAuditBlockedCode) {
		t.Fatalf("wanted audit block, got %d: %s", rec.Code, rec.Body.String())
	}
	f.assertCalls(t, [3]int32{1, 0, 0})
	input := f.openaiInput.Load()
	if input == nil || !bytes.Contains(*input, []byte("data:image/png;base64,"+image)) || !bytes.Contains(*input, []byte("edit this fixture image")) {
		t.Fatal("moderation did not receive both the multipart image and the prompt")
	}
}

func TestRequestAuditRawAudioModeratesMultipartTextOnly(t *testing.T) {
	const endpoint = "/audio/transcriptions"
	const prompt = "transcribe this fixture recording"
	const text = "fixture transcript context"
	const audio = "fLaC\x00audio-fixture-bytes"
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
	f.config.Rules = nil
	f.config.ChannelID, f.config.Model = 0, ""
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("business upstream did not receive the audio attachment: %v", err)
			http.Error(w, "missing fixture audio", http.StatusBadRequest)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != audio || r.FormValue("prompt") != prompt || r.FormValue("text") != text {
			t.Error("business upstream did not receive the original audio and text fields")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"fixture transcription"}`)
	})
	addAuditRelayChannel(t, upstream.URL, auditRelayBusinessModel, 1)
	f.businessHits = append(f.businessHits, hits)
	rawConfig, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(rawConfig))

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, field := range [][2]string{{"model", auditRelayBusinessModel}, {"prompt", prompt}, {"text", text}} {
		if err := form.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	// CreateFormFile uses application/octet-stream; FLAC is not identified as audio by MIME sniffing.
	file, err := form.CreateFormFile("file", "fixture.flac")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, audio); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	c, rec := newBodyLogGinContext(http.MethodPost, "/v1"+endpoint, &body, form.FormDataContentType())
	RawProtocolHandler(RawProtocolOptions{Endpoint: endpoint, Name: "audio_transcriptions"}, c)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fixture transcription") {
		t.Fatalf("wanted a successful transcription, got %d: %s", rec.Code, rec.Body.String())
	}
	f.assertCalls(t, [3]int32{1, 0, 1})
	assertAuditRelayRecords(t, auditRelayRecord{requestaudit.MethodOpenAI, "pass", true})
	rows, _, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Reason, "partially uncovered: uncovered input: audio is not supported") {
		t.Fatalf("wanted one OpenAI record identifying unsupported audio, got %+v (%v)", rows, err)
	}
	input := f.openaiInput.Load()
	var gotText string
	if input == nil || json.Unmarshal(*input, &gotText) != nil || gotText != prompt+"\n"+text {
		t.Fatal("moderation input must contain only the prompt and text fields, without the audio file")
	}
}

func TestRequestAuditRelayRecordsCoverageSeparatelyFromVerdict(t *testing.T) {
	for _, tc := range []struct {
		name, content, verdict, reason string
		openAICalls                    int32
	}{
		{"remote and audio with text", `[{"type":"text","text":"describe these"},{"type":"image_url","image_url":{"url":"https://upstream.example/image.png"}},{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]`, "pass", "partially uncovered: uncovered input: remote image URL is not fetched, audio is not supported", 1},
		{"only remote", `[{"type":"image_url","image_url":{"url":"https://upstream.example/image.png"}}]`, "unaudited", "remote image URL is not fetched", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayPass), 0.1)
			f.config.Rules = nil
			f.config.ChannelID, f.config.Model = 0, ""
			f.addBusiness(t, http.StatusOK)
			f.run(t, "/v1/chat/completions", inbound.InboundTypeOpenAIChat, auditRelayChatBody(tc.content), http.StatusOK)
			f.assertCalls(t, [3]int32{tc.openAICalls, 0, 1})
			rows, _, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
			if err != nil || len(rows) != 1 {
				t.Fatalf("audit records: got %d rows (%v), want 1", len(rows), err)
			}
			if row := rows[0]; row.Verdict != tc.verdict || !strings.Contains(row.Reason, tc.reason) {
				t.Fatalf("verdict=%q reason=%q; want %q with %q", row.Verdict, row.Reason, tc.verdict, tc.reason)
			}
			if tc.openAICalls != 0 {
				input := f.openaiInput.Load()
				if input == nil || string(*input) != `"describe these"` {
					t.Fatal("remote image or audio leaked into moderation input")
				}
			}
		})
	}
}

func TestRequestAuditBodyCacheReadsOnlyOversizeSample(t *testing.T) {
	t.Setenv("OCTOPUS_IMAGES_BODY_MAX_MB", "64")
	t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", t.TempDir())
	body := `{"prompt":"` + strings.Repeat("x", auditBodyCacheCap) + `"}`
	bc, err := bodycache.New(io.NopCloser(strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	input := auditSampleFromBodyCache(bc)()
	if !input.SampleOnly || string(input.Body) != body[:24<<10] || !strings.Contains(input.Uncovered, "32 MiB") {
		t.Fatalf("sample-only=%t, body bytes=%d, uncovered=%q; want the first 24 KiB and the coverage reason", input.SampleOnly, len(input.Body), input.Uncovered)
	}
	cfg := &requestaudit.Config{Enabled: true, OpenAI: &requestaudit.OpenAIConfig{ChannelID: 1, Model: "m"}}
	a := requestaudit.NewAuditor(nil, func(context.Context, int, string, requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		t.Fatal("a clipped fragment must not be sent for moderation")
		return nil, false, nil
	})
	out := a.AuditRequest(t.Context(), cfg, 0, "", input)
	if out.Audited || out.Blocked || !strings.Contains(out.Reason, "32 MiB") {
		t.Fatalf("OpenAI must leave the oversize fragment uncovered without a block: %+v", out)
	}
}

func TestRequestAuditImagesOversizeStillRunsSampleMethods(t *testing.T) {
	t.Setenv("OCTOPUS_IMAGES_BODY_MAX_MB", "64")
	t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", t.TempDir())
	const marker = "oversize-prompt-marker"
	const ruleID = "oversize-sample-rule"
	f := newAuditRelayFixture(t, auditRelayModerationReply(auditRelayBlock), 0.95)
	f.addBusiness(t, http.StatusOK)
	f.config.Rules = append(f.config.Rules, requestaudit.Rule{
		ID: ruleID, Enabled: true, Action: requestaudit.ActionWarn, Threshold: 0.8, Literals: []string{marker},
	})
	rawConfig, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, string(rawConfig))

	prefix := fmt.Sprintf(`{"model":%q,"prompt":%q}`, auditRelayBusinessModel, marker)
	// Even though the prefix parses as JSON, it must not reach OpenAI.
	body := io.MultiReader(strings.NewReader(prefix), strings.NewReader(strings.Repeat(" ", auditBodyCacheCap)))
	c, rec := newBodyLogGinContext(http.MethodPost, "/v1/images/generations", body, "application/json")
	ImagesHandler("/images/generations", c)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), requestAuditBlockedCode) {
		t.Fatalf("wanted audit block, got %d: %s", rec.Code, rec.Body.String())
	}
	f.assertCalls(t, [3]int32{0, 1, 0})
	assertAuditRelayRecords(t,
		auditRelayRecord{requestaudit.MethodLocal, "pass", false},
		auditRelayRecord{requestaudit.MethodOpenAI, "unaudited", false},
		auditRelayRecord{requestaudit.MethodDecisions, "block", true},
	)
	rows, _, err := op.RequestAuditRecordList(t.Context(), op.RequestAuditRecordListFilter{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("audit records: got %d rows (%v), want 3", len(rows), err)
	}
	if row := rows[2]; row.RulesHit != ruleID {
		t.Errorf("local rule hits = %q, want %q", row.RulesHit, ruleID)
	}
	if row := rows[1]; !strings.Contains(row.Reason, "uncovered input: request body exceeds 32 MiB") {
		t.Errorf("OpenAI coverage reason = %q, want the body limit reason", row.Reason)
	}
	const sampleBytes = 24 << 10
	if row := rows[0]; row.SampleText != prefix+strings.Repeat(" ", sampleBytes-len(prefix)) || row.InputTokens != sampleBytes/4 {
		t.Errorf("decisions record: got %d sample bytes / %d tokens, want exact 24 KiB prefix / %d tokens", len(row.SampleText), row.InputTokens, sampleBytes/4)
	}
}
