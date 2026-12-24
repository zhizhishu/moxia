package relay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// HR04r acceptance: per-rule targets and on_error through the real relay Handler.
// The shared scope deliberately does not include the tested user/channel, so every
// positive assertion below must come from the rule's own JSON targets.
const (
	targetsAcceptanceDummyID = 73041
	targetsAcceptanceMarker  = "targets-acceptance-second-marker"
)

type targetsAcceptanceFixture struct {
	openaiHits    *int32
	decisionsHits *int32
	businessHits  []*int32
	openaiID      int
	decisionsID   int
	userKey       dbmodel.APIKey
	otherKey      dbmodel.APIKey
	basePlan      dbmodel.AccessPlan
	targetPlan    dbmodel.AccessPlan
	targets       []dbmodel.AccessRouteTarget
}

func newTargetsAcceptanceFixture(t *testing.T, moderationBody string, decisionsReply func(http.ResponseWriter, *http.Request)) *targetsAcceptanceFixture {
	t.Helper()
	ctx := setupRelayErrorDB(t)
	useAuditHookMocks(t, requestAuditCaller, requestAuditModerationCaller)
	setIdleSetting(t, dbmodel.SettingKeyRouteModeOverride, "fill_first")
	f := &targetsAcceptanceFixture{
		basePlan: dbmodel.AccessPlan{
			Slug: "fixture-base", DisplayName: "fixture base", Enabled: true,
		},
		targetPlan: dbmodel.AccessPlan{
			Slug: "fixture-target", DisplayName: "fixture target", Enabled: true,
		},
	}
	for _, plan := range []*dbmodel.AccessPlan{&f.basePlan, &f.targetPlan} {
		if err := op.AccessPlanCreate(plan, ctx); err != nil {
			t.Fatalf("create fixture plan %q: %v", plan.Slug, err)
		}
	}
	// Both are ordinary, funded test users. Only the second key holds the
	// target plan, so a plan match cannot be confused with a user match.
	for i, key := range []*dbmodel.APIKey{&f.userKey, &f.otherKey} {
		plans := []int{f.basePlan.ID}
		if i == 1 {
			plans = append(plans, f.targetPlan.ID)
		}
		name := fmt.Sprintf("targets-fixture-%d", i)
		user, err := op.UserCreate(dbmodel.UserCreateRequest{
			Username: name, Password: "fixture-password-123",
			Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
			AccessPlanIDs: plans, DefaultAccessPlanID: f.basePlan.ID,
		}, ctx)
		if err != nil {
			t.Fatalf("create fixture user %s: %v", name, err)
		}
		*key = seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-"+name)
		if err := op.APIKeyAccessPlanSet(key.ID, plans, f.basePlan.ID, ctx); err != nil {
			t.Fatalf("bind fixture key to plans: %v", err)
		}
	}

	moderation, openaiHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		var body struct {
			Model string          `json:"model"`
			Input json.RawMessage `json:"input"`
		}
		if !readAuditRelayRequest(t, w, r, "/v1/moderations", auditRelayOpenAIModel, &body) {
			return
		}
		auditRelayModerationReply(moderationBody)(w, r)
	})
	decisions, decisionsHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		var body auditRelayDecisionsRequest
		if !readAuditRelayRequest(t, w, r, "/v1/decisions", auditRelayDecisionsModel, &body) {
			return
		}
		if decisionsReply != nil {
			decisionsReply(w, r)
			return
		}
		var question struct {
			Name string `json:"name"`
		}
		if len(body.Questions) == 0 || json.Unmarshal(body.Questions[0], &question) != nil || question.Name == "" {
			t.Errorf("decisions request lacks a named question: %s", body.Questions)
			http.Error(w, "invalid fixture question", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, auditRelayDecisionReply(question.Name, 0.1))
	})
	f.openaiHits, f.decisionsHits = openaiHits, decisionsHits
	openaiChannel := addAuditRelayChannel(t, moderation.URL, auditRelayOpenAIModel, 1)
	decisionsChannel := addAuditRelayChannel(t, decisions.URL, auditRelayDecisionsModel, 1)
	f.openaiID, f.decisionsID = openaiChannel.ID, decisionsChannel.ID
	return f
}

func (f *targetsAcceptanceFixture) addBusiness(t *testing.T, status int) int {
	t.Helper()
	server, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected business upstream request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = io.WriteString(w, `{"error":{"message":"fixture provider unavailable","type":"server_error"}}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl_targets","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, auditRelayBusinessModel, auditRelayAnswer)
	})
	channel := addAuditRelayChannel(t, server.URL, auditRelayBusinessModel, len(f.businessHits)+1)
	f.businessHits = append(f.businessHits, hits)
	f.targets = append(f.targets, dbmodel.AccessRouteTarget{
		RequestModel: auditRelayBusinessModel, ChannelID: channel.ID, UpstreamModel: auditRelayBusinessModel,
		Mode: dbmodel.GroupModeFillFirst, Priority: len(f.businessHits), Weight: 1, Enabled: true,
	})
	// Explicitly authorize all business candidates in each fixture plan. The
	// dispatch guard must validate membership and the real persisted wire key.
	for _, plan := range []dbmodel.AccessPlan{f.basePlan, f.targetPlan} {
		if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, f.targets, t.Context()); err != nil {
			t.Fatalf("authorize business in fixture plan %q: %v", plan.Slug, err)
		}
	}
	return channel.ID
}

func (f *targetsAcceptanceFixture) counts() [3]int32 {
	var business int32
	for _, hits := range f.businessHits {
		business += atomic.LoadInt32(hits)
	}
	return [3]int32{atomic.LoadInt32(f.openaiHits), atomic.LoadInt32(f.decisionsHits), business}
}

// serve runs the real public auth middleware and Handler. An empty plan header
// uses the key's actual base plan; the targeted case selects its granted plan.
func (f *targetsAcceptanceFixture) serve(t *testing.T, raw, content string, key dbmodel.APIKey, plan string) *httptest.ResponseRecorder {
	t.Helper()
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, raw)
	return doRequestLimitEndpoint(t, tierChatRouter(), http.MethodPost, tierChatPath, key.APIKey, plan, auditRelayChatBody(fmt.Sprintf("%q", content)))
}

func targetsAcceptanceConfig(f *targetsAcceptanceFixture, rulesJSON string) string {
	return fmt.Sprintf(`{"enabled":true,"scope":"channels","channel_id":%d,"model":%q,"channel_ids":[%d],"openai":{"channel_id":%d,"model":%q,"category_thresholds":{"hate":0.5}},"rules":[%s]}`,
		f.decisionsID, auditRelayDecisionsModel, targetsAcceptanceDummyID,
		f.openaiID, auditRelayOpenAIModel, rulesJSON)
}

// TestRequestAuditTargetsAcceptanceUnionPrecheckBlocksBeforeBusiness proves each
// positive user_ids/plan_ids/channel_ids target extends an otherwise non-matching
// scope, runs the common OpenAI precheck, blocks before business, and sends a
// friendly refusal with zero business upstream calls.
func TestRequestAuditTargetsAcceptanceUnionPrecheckBlocksBeforeBusiness(t *testing.T) {
	for _, tc := range []struct {
		name       string
		targetUser bool
		targetPlan bool
		useChanID  bool
	}{
		{name: "user_ids", targetUser: true},
		{name: "plan_ids", targetPlan: true},
		{name: "channel_ids", useChanID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTargetsAcceptanceFixture(t, auditRelayBlock, nil)
			businessID := f.addBusiness(t, http.StatusOK)
			channelID := targetsAcceptanceDummyID
			if tc.useChanID {
				channelID = businessID
			}
			key, plan := f.otherKey, ""
			if tc.targetUser {
				key = f.userKey
			}
			if tc.targetPlan {
				plan = f.targetPlan.Slug
			}
			rule := fmt.Sprintf(`{"id":%q,"name":"fixture targeted","enabled":true,"instructions":"Evaluate the fixture request.","action":"block","threshold":0.8,"always_review":true,"on_error":"block","targets":{"user_ids":[%d],"plan_ids":[%d],"channel_ids":[%d]}}`,
				"targeted-union-"+tc.name, f.userKey.UserID, f.targetPlan.ID, channelID)
			rec := f.serve(t, targetsAcceptanceConfig(f, rule), "fixture targeted acceptance request", key, plan)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
				!strings.Contains(body, "content_filter") || strings.Contains(body, auditRelayAnswer) {
				t.Fatalf("status=%d body=%s, want friendly targeted refusal", rec.Code, body)
			}
			if got := f.counts(); got != [3]int32{1, 0, 0} {
				t.Fatalf("calls (OpenAI, decisions, business) = %v, want [1 0 0]", got)
			}
		})
	}
}

// TestRequestAuditTargetsAcceptanceTargetOnlyScope proves scope=channels with no
// public includes is still entered when the only selector is a rule target, and
// that an unmatched user is not widened into site-wide auditing.
func TestRequestAuditTargetsAcceptanceTargetOnlyScope(t *testing.T) {
	f := newTargetsAcceptanceFixture(t, auditRelayBlock, nil)
	f.addBusiness(t, http.StatusOK)
	rule := fmt.Sprintf(`{"id":"targeted-only-scope","name":"fixture target only","enabled":true,"instructions":"Evaluate the fixture request.","action":"block","threshold":0.8,"always_review":true,"on_error":"block","targets":{"user_ids":[%d]}}`, f.userKey.UserID)
	raw := fmt.Sprintf(`{"enabled":true,"scope":"channels","channel_id":%d,"model":%q,"openai":{"channel_id":%d,"model":%q,"category_thresholds":{"hate":0.5}},"rules":[%s]}`,
		f.decisionsID, auditRelayDecisionsModel, f.openaiID, auditRelayOpenAIModel, rule)

	blocked := f.serve(t, raw, "fixture targeted acceptance request", f.userKey, "")
	if body := blocked.Body.String(); blocked.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
		!strings.Contains(body, "content_filter") || strings.Contains(body, auditRelayAnswer) {
		t.Fatalf("target-only scope matched user: status=%d body=%s, want friendly refusal", blocked.Code, body)
	}
	if got := f.counts(); got != [3]int32{1, 0, 0} {
		t.Fatalf("matched target-only calls = %v, want [1 0 0]", got)
	}

	allowed := f.serve(t, raw, "fixture targeted acceptance request", f.otherKey, "")
	if body := allowed.Body.String(); allowed.Code != http.StatusOK || !strings.Contains(body, auditRelayAnswer) ||
		strings.Contains(body, requestaudit.DefaultBlockMessage) {
		t.Fatalf("target-only scope unmatched user: status=%d body=%s, want business answer", allowed.Code, body)
	}
	if got := f.counts(); got != [3]int32{1, 0, 1} {
		t.Fatalf("unmatched target-only calls = %v, want [1 0 1]", got)
	}
}

// TestRequestAuditTargetsAcceptanceLunaBlocksAfterOpenAIPass covers the common
// OpenAI precheck passing while the targeted natural-language rule is blocked by
// Luna (the decisions caller); business upstream must stay untouched.
func TestRequestAuditTargetsAcceptanceLunaBlocksAfterOpenAIPass(t *testing.T) {
	reply := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, auditRelayDecisionReply("targeted-luna-block", 0.95))
	}
	f := newTargetsAcceptanceFixture(t, auditRelayPass, reply)
	f.addBusiness(t, http.StatusOK)
	rule := fmt.Sprintf(`{"id":"targeted-luna-block","name":"fixture Luna block","enabled":true,"instructions":"Evaluate the fixture request.","action":"block","threshold":0.8,"always_review":true,"on_error":"allow","targets":{"user_ids":[%d]}}`,
		f.userKey.UserID)
	rec := f.serve(t, targetsAcceptanceConfig(f, rule), "fixture targeted acceptance request", f.userKey, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
		!strings.Contains(body, "content_filter") || strings.Contains(body, auditRelayAnswer) {
		t.Fatalf("status=%d body=%s, want friendly targeted refusal", rec.Code, body)
	}
	if got := f.counts(); got != [3]int32{1, 1, 0} {
		t.Fatalf("calls (OpenAI, decisions, business) = %v, want [1 1 0]", got)
	}
}

// TestRequestAuditTargetsAcceptanceOnError exercises on_error allow/block JSON
// through the real Handler when the targeted natural-language Luna review is
// unavailable or misses its required answer.
func TestRequestAuditTargetsAcceptanceOnError(t *testing.T) {
	for _, onError := range []string{"allow", "block"} {
		for _, failure := range []string{"unavailable", "missing_answer"} {
			t.Run(onError+"_"+failure, func(t *testing.T) {
				reply := func(w http.ResponseWriter, _ *http.Request) {
					if failure == "unavailable" {
						http.Error(w, `{"error":{"message":"fixture reviewer unavailable"}}`, http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, auditRelayDecisionReply("fixture-unrelated-rule", 0.1))
				}
				f := newTargetsAcceptanceFixture(t, auditRelayPass, reply)
				f.addBusiness(t, http.StatusOK)
				rule := fmt.Sprintf(`{"id":"targeted-on-error-%s-%s","name":"fixture on_error","enabled":true,"instructions":"Evaluate the targeted fixture request.","action":"block","threshold":0.8,"always_review":true,"on_error":%q,"targets":{"user_ids":[%d]}}`,
					onError, failure, onError, f.userKey.UserID)
				rec := f.serve(t, targetsAcceptanceConfig(f, rule), "fixture targeted acceptance request", f.userKey, "")
				body := rec.Body.String()
				if onError == "block" {
					if rec.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
						!strings.Contains(body, "content_filter") || strings.Contains(body, auditRelayAnswer) {
						t.Fatalf("status=%d body=%s, want friendly refusal for on_error=block", rec.Code, body)
					}
					if got := f.counts(); got != [3]int32{1, 1, 0} {
						t.Fatalf("calls = %v, want [1 1 0]", got)
					}
					return
				}
				if rec.Code != http.StatusOK || !strings.Contains(body, auditRelayAnswer) || strings.Contains(body, requestaudit.DefaultBlockMessage) {
					t.Fatalf("status=%d body=%s, want business answer for on_error=allow", rec.Code, body)
				}
				if got := f.counts(); got != [3]int32{1, 1, 1} {
					t.Fatalf("calls = %v, want [1 1 1]", got)
				}
			})
		}
	}
}

// TestRequestAuditTargetsAcceptanceUnmatchedUserNotAudited keeps the old rule:
// an unmatched ordinary user is not pulled into the targeted scope.
func TestRequestAuditTargetsAcceptanceUnmatchedUserNotAudited(t *testing.T) {
	f := newTargetsAcceptanceFixture(t, auditRelayBlock, nil)
	f.addBusiness(t, http.StatusOK)
	rule := fmt.Sprintf(`{"id":"targeted-unmatched-user","name":"fixture targeted","enabled":true,"instructions":"Evaluate the fixture request.","action":"block","threshold":0.8,"always_review":true,"on_error":"block","targets":{"user_ids":[%d],"plan_ids":[%d]}}`,
		f.userKey.UserID, f.targetPlan.ID)
	rec := f.serve(t, targetsAcceptanceConfig(f, rule), "fixture targeted acceptance request", f.otherKey, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, auditRelayAnswer) || strings.Contains(body, requestaudit.DefaultBlockMessage) {
		t.Fatalf("status=%d body=%s, want normal business answer", rec.Code, body)
	}
	if got := f.counts(); got != [3]int32{0, 0, 1} {
		t.Fatalf("calls (OpenAI, decisions, business) = %v, want [0 0 1]", got)
	}
}

// TestRequestAuditTargetsAcceptanceSerialFailoverDoesNotReusePass runs a real
// serial Handler with two business channels: the first targeted channel passes
// then fails upstream (503); its pass must not be reused for the second channel,
// whose own targeted block must stop the request with zero calls to it.
func TestRequestAuditTargetsAcceptanceSerialFailoverDoesNotReusePass(t *testing.T) {
	f := newTargetsAcceptanceFixture(t, auditRelayPass, nil)
	firstID := f.addBusiness(t, http.StatusServiceUnavailable)
	secondID := f.addBusiness(t, http.StatusOK)
	thirdID := f.addBusiness(t, http.StatusOK)
	rules := fmt.Sprintf(`{"id":"targeted-first-pass","name":"first","enabled":true,"action":"block","threshold":0.8,"always_review":true,"on_error":"allow","literals":["never-present-first-marker"],"targets":{"channel_ids":[%d]}},{"id":"targeted-second-block","name":"second","enabled":true,"action":"block","threshold":0.8,"always_review":true,"on_error":"block","literals":[%q],"targets":{"channel_ids":[%d]}}`,
		firstID, targetsAcceptanceMarker, secondID)
	raw := fmt.Sprintf(`{"enabled":true,"scope":"channels","channel_ids":[%d],"rules":[%s]}`, targetsAcceptanceDummyID, rules)
	rec := f.serve(t, raw, targetsAcceptanceMarker, f.userKey, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, requestaudit.DefaultBlockMessage) ||
		!strings.Contains(body, "content_filter") || strings.Contains(body, auditRelayAnswer) {
		t.Fatalf("status=%d body=%s, want friendly targeted refusal", rec.Code, body)
	}
	if first, second, third := atomic.LoadInt32(f.businessHits[0]), atomic.LoadInt32(f.businessHits[1]), atomic.LoadInt32(f.businessHits[2]); first != 1 || second != 0 || third != 0 {
		t.Fatalf("business calls by channel = %d/%d/%d, want 1/0/0 (first %d, second %d, third %d)", first, second, third, firstID, secondID, thirdID)
	}
	if got := f.counts(); got != [3]int32{0, 0, 1} {
		t.Fatalf("calls (OpenAI, decisions, business) = %v, want [0 0 1]", got)
	}
}
