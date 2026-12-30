package batchimage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestU5WorkerPreservesHoldAndBindingUntilUpstreamProgress(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	ownerID := seedBatchImageUser(t, ctx, 100)
	const (
		modelName = "gemini-u5-fixture"
		key       = "u5-fake-api-key"
	)
	var (
		mu      sync.Mutex
		ops     []string
		uploads int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-Goog-Api-Key") != key {
			t.Error("worker used a different credential from its task binding")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/v1beta/files"):
			ops = append(ops, "upload")
			uploads++
			if uploads == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"message":"fixture throttled"}}`)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(payload), "u5 batch prompt") {
				t.Errorf("upload does not carry the submitted JSONL: %v", err)
			}
			_, _ = io.WriteString(w, `{"file":{"name":"files/u5-input"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1beta/models/"+modelName+":batchGenerateContent":
			ops = append(ops, "create")
			payload, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(payload), "files/u5-input") {
				t.Errorf("create does not use the uploaded file: %v", err)
			}
			_, _ = io.WriteString(w, `{"name":"batches/u5-job","state":"JOB_STATE_PENDING"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1beta/batches/u5-job":
			ops = append(ops, "poll")
			_, _ = io.WriteString(w, `{"state":"JOB_STATE_RUNNING"}`)
		default:
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	channel := &model.Channel{
		Name:     "u5-worker-channel",
		Type:     outbound.OutboundTypeGemini,
		Enabled:  true,
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: key}},
		BatchImage: &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   []string{modelName},
		},
	}
	if err := op.ChannelCreate(channel, ctx); err != nil {
		t.Fatal(err)
	}
	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, UnitPrice: 1, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: DefaultResolver(),
	}
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  ownerID,
		OwnerTokenID: seedBatchBillingKey(t, ownerID, 0),
		Model:        modelName,
		Items:        []SubmitItem{{CustomID: "fixture-item", Prompt: "u5 batch prompt", OutputCount: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertProgress := func(status, providerJob, inputRef string, wantOps []string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(ops, wantOps) {
			t.Fatalf("upstream operations = %v, want %v", ops, wantOps)
		}
		stored := reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != status || stored.ChannelID != channel.ID || stored.ChannelKeyID != channel.Keys[0].ID ||
			stored.ProviderJobName != providerJob || stored.ProviderInputRef != inputRef ||
			stored.HoldAmount != 1 || stored.ChargedAmount != 0 || stored.SettledAt != 0 {
			t.Fatalf("unexpected task progress: %+v", stored)
		}
		owner, err := op.UserGet(ownerID)
		if err != nil || owner.Balance != 99 {
			t.Fatalf("owner balance = %v, want 99, err=%v", owner.Balance, err)
		}
	}
	worker := NewWorker(service)
	assertProgress(model.BatchImageJobStatusQueued, "", "", nil)
	worker.RunOnce(ctx)
	assertProgress(model.BatchImageJobStatusQueued, "", "", []string{"upload"})
	worker.RunOnce(ctx)
	assertProgress(model.BatchImageJobStatusSubmitted, "batches/u5-job", "files/u5-input", []string{"upload", "upload", "create"})
	worker.RunOnce(ctx)
	assertProgress(model.BatchImageJobStatusSubmitted, "batches/u5-job", "files/u5-input", []string{"upload", "upload", "create", "poll"})
}

type u5ResultReader struct {
	io.Reader
	closes int
}

func (r *u5ResultReader) Close() error {
	r.closes++
	return nil
}

type u5ResultProvider struct {
	fakeProvider
	reader *u5ResultReader
	opens  int
}

func (p *u5ResultProvider) OpenResult(context.Context, ResultRequest) (io.ReadCloser, error) {
	p.opens++
	return p.reader, nil
}

func TestU5ResultStreamClosesOnCallbackError(t *testing.T) {
	reader := &u5ResultReader{Reader: strings.NewReader(fakeResultLine("one", []byte("fixture-image")))}
	provider := &u5ResultProvider{reader: reader}
	resolve := func(context.Context, *model.BatchImageJob) (Provider, ChannelContext, error) {
		return provider, ChannelContext{}, nil
	}
	item := model.BatchImageItem{CustomID: "one", Status: model.BatchImageItemStatusFailed, SourceLineNumber: 1}
	callbackErr := errors.New("fixture client disconnected")
	callbacks := 0
	onImage := func(ItemImage) error {
		callbacks++
		if reader.closes != 0 {
			t.Fatal("upstream reader closed before the active callback finished")
		}
		return callbackErr
	}
	if err := StreamAllImages(t.Context(), resolve, testJob(), []model.BatchImageItem{item}, onImage); err != nil ||
		provider.opens != 0 || callbacks != 0 {
		t.Fatalf("no successful item: opens=%d callbacks=%d err=%v", provider.opens, callbacks, err)
	}
	item.Status = model.BatchImageItemStatusSuccess
	err := StreamAllImages(t.Context(), resolve, testJob(), []model.BatchImageItem{item}, onImage)
	if !errors.Is(err, callbackErr) || provider.opens != 1 || callbacks != 1 || reader.closes != 1 {
		t.Fatalf("callback failure: opens=%d callbacks=%d closes=%d err=%v", provider.opens, callbacks, reader.closes, err)
	}
}
