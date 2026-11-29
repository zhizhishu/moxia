package task

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/relay"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestPolicyReplayEntranceAsyncImageExecutor(t *testing.T) {
	ctx := setupImageTaskPollTestDB(t)
	owner := createImageTaskPollTestUser(t, ctx, 5)
	other, err := op.UserCreate(model.UserCreateRequest{
		Username: "image-replay-other", Password: "test-password-123",
		Role: model.UserRoleUser, Status: model.UserStatusActive, Balance: 5,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	const modelName = "image-poll-test-model"
	requestBody := fmt.Sprintf(`{"model":"image-poll-test-model","prompt":"A watercolor of a quiet garden. Study %s."}`, rand.Text())
	const safeMessage = "identical request content was refused by upstream content policy; identical resends stay blocked until the block expires or an administrator releases it"
	business := newImageTaskUpstreamStub()
	business.setResponse(http.StatusForbidden, `{"error":{"code":"cyber_policy","message":"fixture private upstream diagnostic"}}`)
	createImageTaskPollTestChannel(t, ctx, business.server(t).URL)
	var previousPrice model.LLMPrice
	if existing := price.GetLLMPrice(modelName); existing != nil {
		previousPrice = *existing
	}
	price.SetLLMPrice(modelName, model.LLMPrice{Input: 1, Output: 1})
	t.Cleanup(func() { price.SetLLMPrice(modelName, previousPrice) })
	for key, value := range map[model.SettingKey]string{
		model.SettingKeyAsyncImageEnabled: "true", model.SettingKeyRequestAudit: "",
	} {
		if err := op.SettingSetString(key, value); err != nil {
			t.Fatal(err)
		}
	}

	enqueue := func(userID int, body string) model.ImageTask {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(body)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("user_id", userID)
		relay.ImagesAsyncSubmit(model.ImageTaskEndpointGenerations, c)
		var response struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusAccepted || response.ID == "" {
			t.Fatalf("enqueue for user %d: status=%d body=%s decode=%v", userID, rec.Code, rec.Body.String(), err)
		}
		return reloadImageTask(t, ctx, response.ID)
	}
	// Admit both copies before the refusal so the duplicate reaches the executor,
	// even when the submit handler also has a replay check.
	first, replay, crossUser := enqueue(owner.ID, requestBody), enqueue(owner.ID, requestBody), enqueue(other.ID, requestBody)
	executeOneImageTask(ctx, first)
	if task := reloadImageTask(t, ctx, first.TaskID); task.Status != model.ImageTaskStatusFailed || business.hitCount() != 1 {
		t.Fatalf("first refusal: status=%s business=%d, want failed after one upstream call", task.Status, business.hitCount())
	}
	business.setResponse(http.StatusOK, `{"created":1700000000,"data":[{"b64_json":"YWJj"}]}`)

	var auditCalls atomic.Int32
	audit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/decisions" {
			t.Errorf("unexpected audit request: %s %s", r.Method, r.URL.Path)
		}
		auditCalls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests) // Never populate the decision cache.
	}))
	t.Cleanup(audit.Close)
	auditChannel := model.Channel{
		Name: "image-executor-policy-audit", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: "fixture-audit", SelectedModels: []string{"fixture-audit"},
		BaseUrls: []model.BaseUrl{{URL: audit.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-audit-key"}},
	}
	if err := op.ChannelCreate(&auditChannel, ctx); err != nil {
		t.Fatal(err)
	}
	auditConfig := fmt.Sprintf(`{"enabled":true,"scope":"global","channel_id":%d,"model":"fixture-audit","rules":[{"id":"fixture","enabled":true,"instructions":"Check the fictional fixture.","action":"block","threshold":0.5}]}`, auditChannel.ID)
	if err := op.SettingSetString(model.SettingKeyRequestAudit, auditConfig); err != nil {
		t.Fatal(err)
	}
	// Exercise the configured auditor with unrelated content at normal submit.
	// An unwired fake audit endpoint must not make the worker assertion pass.
	controlBody := fmt.Sprintf(`{"model":"image-poll-test-model","prompt":"A postcard study %s."}`, rand.Text())
	control := enqueue(other.ID, controlBody)
	if auditCalls.Load() != 1 {
		t.Errorf("audit fixture did not dispatch exactly once for a normal submit, calls=%d", auditCalls.Load())
	}
	if _, err := op.ImageTaskStatusCAS(ctx, control.ID, model.ImageTaskStatusProcessing, model.ImageTaskStatusFailed, nil); err != nil {
		t.Fatal(err)
	}

	beforeBusiness, beforeAudit := business.hitCount(), auditCalls.Load()
	executeOneImageTask(ctx, replay)
	if gotBusiness, gotAudit := business.hitCount()-beforeBusiness, auditCalls.Load()-beforeAudit; gotBusiness != 0 || gotAudit != 0 {
		t.Errorf("executor replay called business=%d audit=%d, want (0,0)", gotBusiness, gotAudit)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/images/tasks/"+replay.TaskID, nil).WithContext(ctx)
	c.Params = gin.Params{{Key: "task_id", Value: replay.TaskID}}
	c.Set("user_id", owner.ID)
	relay.ImagesAsyncGet(c)
	var poll struct {
		Status string `json:"status"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &poll); err != nil || rec.Code != http.StatusOK ||
		poll.Status != model.ImageTaskStatusFailed || poll.Error.Message != safeMessage {
		t.Errorf("poll replay: status=%d body=%s decode=%v, want failed with fixed policy message", rec.Code, rec.Body.String(), err)
	}

	beforeBusiness = business.hitCount()
	executeOneImageTask(ctx, crossUser)
	if task := reloadImageTask(t, ctx, crossUser.TaskID); task.Status != model.ImageTaskStatusCompleted || business.hitCount()-beforeBusiness != 1 {
		t.Errorf("other user: status=%s business delta=%d, want completed after one upstream call", task.Status, business.hitCount()-beforeBusiness)
	}
}
