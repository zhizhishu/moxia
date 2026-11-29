package batchimage

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestPolicyReplayEntranceBatchImageWorker(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	ownerID := seedBatchImageUser(t, ctx, 5)
	other, err := op.UserCreate(model.UserCreateRequest{
		Username: "batch-replay-other", Password: "test-password-123",
		Role: model.UserRoleUser, Status: model.UserStatusActive, Balance: 5,
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	const modelName = "batch-policy-fixture"
	prompt := "A watercolor of a quiet garden. Study " + rand.Text() + "."
	const safeMessage = "identical request content was refused by upstream content policy; identical resends stay blocked until the block expires or an administrator releases it"
	var businessCalls, auditCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/decisions":
			auditCalls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		case r.URL.Path == "/upload/v1beta/files":
			if businessCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"code":"cyber_policy","message":"fixture private upstream diagnostic"}}`)
				return
			}
			fmt.Fprint(w, `{"file":{"name":"files/test-input"}}`)
		case r.URL.Path == "/v1beta/models/batch-policy-fixture:batchGenerateContent":
			businessCalls.Add(1)
			fmt.Fprint(w, `{"name":"batches/test-job","state":"JOB_STATE_PENDING"}`)
		default:
			businessCalls.Add(1)
			t.Errorf("unexpected fake business call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(up.Close)
	channel := model.Channel{
		Name: "batch-replay-entrance", Type: outbound.OutboundTypeGemini, Enabled: true, Model: modelName,
		BaseUrls:   []model.BaseUrl{{URL: up.URL}},
		Keys:       []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-batch-key"}},
		BatchImage: &model.ChannelBatchImage{Provider: model.BatchImageProviderGeminiAPI, Models: []string{modelName}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	auditChannel := model.Channel{
		Name: "batch-worker-policy-audit", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: "fixture-audit", SelectedModels: []string{"fixture-audit"},
		BaseUrls: []model.BaseUrl{{URL: up.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-audit-key"}},
	}
	if err := op.ChannelCreate(&auditChannel, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyRequestAudit, ""); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Resolver: defaultResolver, Settings: func(context.Context) Settings { return Settings{Enabled: true} }}
	worker := NewWorker(svc)
	enqueue := func(userID int) *model.BatchImageJob {
		t.Helper()
		job, err := svc.Submit(ctx, SubmitInput{
			OwnerUserID: userID, OwnerTokenID: userID, Model: modelName,
			Items: []SubmitItem{{CustomID: "garden", Prompt: prompt}},
		})
		if err != nil {
			t.Fatalf("enqueue for user %d: %v", userID, err)
		}
		return job
	}
	advance := func(job *model.BatchImageJob) *model.BatchImageJob {
		t.Helper()
		if err := worker.advanceOne(ctx, job); err != nil {
			t.Fatalf("advance %s: %v", job.BatchID, err)
		}
		stored, err := op.BatchImageGetByBatchID(ctx, job.BatchID)
		if err != nil || stored == nil {
			t.Fatalf("read batch %s: %v", job.BatchID, err)
		}
		return stored
	}

	// Real submissions fill every worker field before the first refusal. Drive
	// jobs serially so the worker check happens after that refusal is recorded.
	first, replay, crossUser := enqueue(ownerID), enqueue(ownerID), enqueue(other.ID)
	if stored := advance(first); stored.Status != model.BatchImageJobStatusFailed || businessCalls.Load() != 1 {
		t.Fatalf("first refusal: status=%s business=%d, want failed after one upstream call", stored.Status, businessCalls.Load())
	}
	config := fmt.Sprintf(`{"enabled":true,"scope":"global","channel_id":%d,"model":"fixture-audit","rules":[{"id":"fixture","enabled":true,"instructions":"Check the fictional fixture.","action":"block","threshold":0.5}]}`, auditChannel.ID)
	if err := op.SettingSetString(model.SettingKeyRequestAudit, config); err != nil {
		t.Fatal(err)
	}

	beforeBusiness, beforeAudit := businessCalls.Load(), auditCalls.Load()
	stored := advance(replay)
	if gotBusiness, gotAudit := businessCalls.Load()-beforeBusiness, auditCalls.Load()-beforeAudit; gotBusiness != 0 || gotAudit != 0 {
		t.Errorf("worker replay called business=%d audit=%d, want (0,0)", gotBusiness, gotAudit)
	}
	if stored.Status != model.BatchImageJobStatusFailed || stored.ErrorMessage != safeMessage {
		t.Errorf("worker replay: status=%s message=%q, want failed with fixed policy message", stored.Status, stored.ErrorMessage)
	}
	beforeBusiness = businessCalls.Load()
	if stored := advance(crossUser); stored.Status != model.BatchImageJobStatusSubmitted || businessCalls.Load()-beforeBusiness != 2 {
		t.Errorf("other user: status=%s business delta=%d, want submitted after upload and create", stored.Status, businessCalls.Load()-beforeBusiness)
	}
}
