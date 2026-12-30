package batchimage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// U5 验收：批量图片的每一次真实上游操作都认一张渠道闸门票
// （internal/relay/balancer/channel_gate.go）。
//
// 这两个用例只用本进程内的假上游（httptest），不碰任何真实上游、不发网络请求。
// 盯着的是"票"这件事，而不是某个内部函数长什么样：
//   - 一次 provider 操作 = 一张票；它内部的 HTTP 跳数不再额外吃名额；
//   - 闸满时真实出站为 0，任务状态、尝试与资金保持原值（留待下一轮）；
//   - 每条出口（读完、找不到、客户端断开、超时、上游报错）都把并发位还回去；
//   - 渠道绑定（渠道 + Key）在提交后不再漂移，取图/取消也照着它走。

const (
	u5GateModel      = "gemini-u5-gate-fixture"
	u5GateKey        = "u5-gate-fake-api-key"
	u5GateJobName    = "batches/u5-gate-job"
	u5GateResultRef  = "files/u5-gate-result"
	u5GatePrompt     = "u5 gate prompt"
	u5GateImageBytes = "U5-GATE-IMAGE-BYTES"

	u5VertexModel      = "gemini-2.5-flash-image"
	u5VertexBucket     = "u5-bucket"
	u5VertexJobID      = "1"
	u5VertexJobName    = "projects/proj/locations/global/batchPredictionJobs/1"
	u5VertexAlphaBytes = "U5-VERTEX-ALPHA-BYTES"
	u5VertexBetaBytes  = "U5-VERTEX-BETA-BYTES"
)

// u5GeminiFixture 是假 Gemini 上游：只记事、不联网。
//
// 它对每一次调用都核对渠道 Key——批量任务用的是任务行上钉死的那把 Key，
// 半路换成别的 Key 会在这里立刻暴露。
type u5GeminiFixture struct {
	t      *testing.T
	apiKey string

	mu   sync.Mutex
	ops  []string
	slow bool
}

func newU5GeminiFixture(t *testing.T, apiKey string) (*u5GeminiFixture, *httptest.Server) {
	t.Helper()
	fixture := &u5GeminiFixture{t: t, apiKey: apiKey}
	server := httptest.NewTLSServer(http.HandlerFunc(fixture.handle))
	prevTransport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() {
		http.DefaultTransport = prevTransport
	})
	t.Cleanup(server.Close)
	return fixture, server
}

func (f *u5GeminiFixture) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	slow := f.slow
	f.mu.Unlock()

	if got := r.Header.Get("X-Goog-Api-Key"); got != f.apiKey {
		f.t.Errorf("upstream call %s %s carried key %q, want the task-bound key", r.Method, r.URL.Path, got)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/v1beta/files"):
		payload, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(payload), u5GatePrompt) {
			f.t.Errorf("upload does not carry the submitted jsonl")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.record("upload")
		_, _ = io.WriteString(w, `{"file":{"name":"files/u5-gate-input"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1beta/models/"+u5GateModel+":batchGenerateContent":
		_, _ = io.ReadAll(r.Body)
		f.record("create")
		_, _ = io.WriteString(w, `{"name":"`+u5GateJobName+`","state":"JOB_STATE_PENDING"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1beta/"+u5GateJobName:
		f.record("poll")
		_, _ = io.WriteString(w, `{"state":"JOB_STATE_SUCCEEDED","output":{"responsesFile":"`+u5GateResultRef+`"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1beta/"+u5GateJobName+":cancel":
		f.record("cancel")
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v1beta/"+u5GateResultRef:
		f.record("meta")
		_, _ = io.WriteString(w, `{"downloadUri":"https://`+r.Host+`/u5-gate-download"}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/v1beta/files/u5-gate-input":
		// 私有对象的清理走原来那条路径（任务书 §2：不占门票）。
		f.record("cleanup")
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodGet && r.URL.Path == "/u5-gate-download":
		if slow {
			// 超时用例：让下载挂住，等调用方的 ctx 到期。
			time.Sleep(300 * time.Millisecond)
		}
		f.record("result")
		_, _ = io.WriteString(w, fakeResultLine("alpha", []byte(u5GateImageBytes)))
	default:
		f.t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *u5GeminiFixture) record(op string) {
	f.mu.Lock()
	f.ops = append(f.ops, op)
	f.mu.Unlock()
}

func (f *u5GeminiFixture) operations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

func (f *u5GeminiFixture) setSlow(slow bool) {
	f.mu.Lock()
	f.slow = slow
	f.mu.Unlock()
}

// u5VertexFixture 是假 Vertex 上游：token + GCS（上传/列前缀/按分片下载）+ 建作业/轮询/取消。
type u5VertexFixture struct {
	t *testing.T

	mu           sync.Mutex
	ops          []string
	outputPrefix string
}

func newU5VertexFixture(t *testing.T) (*u5VertexFixture, *httptest.Server) {
	t.Helper()
	fixture := &u5VertexFixture{t: t}
	server := httptest.NewServer(http.HandlerFunc(fixture.handle))
	t.Cleanup(server.Close)
	return fixture, server
}

func (f *u5VertexFixture) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/token"):
		_ = r.ParseForm()
		f.record("token")
		_, _ = io.WriteString(w, `{"access_token":"u5-vertex-token","expires_in":3600}`)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/"):
		if got := r.Header.Get("Authorization"); got != "Bearer u5-vertex-token" {
			f.t.Errorf("gcs upload auth = %q, want the exchanged token", got)
		}
		_, _ = io.ReadAll(r.Body)
		f.record("upload")
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":cancel"):
		f.record("cancel")
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/batchPredictionJobs"):
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			OutputConfig struct {
				GCSDestination struct {
					OutputURIPrefix string `json:"outputUriPrefix"`
				} `json:"gcsDestination"`
			} `json:"outputConfig"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("create job body is not json: %v", err)
		}
		f.mu.Lock()
		f.outputPrefix = body.OutputConfig.GCSDestination.OutputURIPrefix
		f.mu.Unlock()
		f.record("create")
		_, _ = io.WriteString(w, `{"name":"`+u5VertexJobName+`","state":"JOB_STATE_PENDING"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/batchPredictionJobs/"+u5VertexJobID):
		f.record("poll")
		_, _ = io.WriteString(w, `{"state":"JOB_STATE_RUNNING","outputInfo":{"gcsOutputDirectory":"`+f.resultURI()+`"}}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/"+u5VertexBucket+"/o/"):
		object := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+u5VertexBucket+"/o/")
		f.record("shard")
		switch {
		case strings.HasSuffix(object, "00000-of-00002.jsonl"):
			_, _ = io.WriteString(w, fakeResultLine("alpha", []byte(u5VertexAlphaBytes)))
		case strings.HasSuffix(object, "00001-of-00002.jsonl"):
			_, _ = io.WriteString(w, fakeResultLine("beta", []byte(u5VertexBetaBytes)))
		default:
			f.t.Errorf("unexpected gcs object %q", object)
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodGet && r.URL.Query().Get("prefix") != "":
		f.record("list")
		base := f.prefixPath()
		payload, _ := json.Marshal(map[string]any{
			"items": []map[string]string{
				{"name": base + "/predictions-00000-of-00002.jsonl"},
				{"name": base + "/predictions-00001-of-00002.jsonl"},
			},
		})
		_, _ = w.Write(payload)
	default:
		f.t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *u5VertexFixture) record(op string) {
	f.mu.Lock()
	f.ops = append(f.ops, op)
	f.mu.Unlock()
}

func (f *u5VertexFixture) operations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

// resultURI 是建作业时上游拿到的输出前缀（作业完成后回读结果就用它）。
func (f *u5VertexFixture) resultURI() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outputPrefix
}

func (f *u5VertexFixture) prefixPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.TrimPrefix(f.outputPrefix, "gs://"+u5VertexBucket+"/")
}

// u5OpsSince 返回自下标 index 之后新记录的上游跳。
func u5OpsSince(ops []string, index int) []string {
	if index < 0 {
		index = 0
	}
	if index > len(ops) {
		index = len(ops)
	}
	return ops[index:]
}

// u5GeminiChannel 造一个"并发位只有 1"的 Gemini 批处理渠道：并发上限是观测
// "票还不还"的唯一标尺——漏还一张票，下一次准入就会被同一个标尺挡住。
func u5GeminiChannel(baseURL string) *model.Channel {
	return &model.Channel{
		Name:          "u5-gate-channel",
		Type:          outbound.OutboundTypeGemini,
		Enabled:       true,
		BaseUrls:      []model.BaseUrl{{URL: baseURL}},
		Keys:          []model.ChannelKey{{Enabled: true, ChannelKey: u5GateKey}},
		MaxConcurrent: 1,
		BatchImage: &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   []string{u5GateModel},
		},
	}
}

func u5TestService() *Service {
	return &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, UnitPrice: 1, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: DefaultResolver(),
	}
}

func u5SubmitOneItem(t *testing.T, ctx context.Context, service *Service, ownerID int, modelName string) *model.BatchImageJob {
	t.Helper()
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  ownerID,
		OwnerTokenID: seedBatchBillingKey(t, ownerID, 0),
		Model:        modelName,
		Items: []SubmitItem{{
			CustomID:    "alpha",
			Prompt:      u5GatePrompt,
			OutputCount: 1,
		}},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	return job
}

// TestBatchProviderSharesChannelGate 是 U5 的验收主用例：批量图片与普通请求共享
// 同一道渠道硬闸。
func TestBatchProviderSharesChannelGate(t *testing.T) {
	// 普通 Gemini 请求先占满同渠道，worker 的 Submit/Poll 必须零上游且状态资金不动；
	// 释放之后每一轮各触发一次真实操作。
	t.Run("a busy channel keeps submit and poll off the wire", func(t *testing.T) {
		ctx := setupBatchImageServiceTest(t)
		balancer.ResetChannelGates()
		t.Cleanup(balancer.ResetChannelGates)
		ownerID := seedBatchImageUser(t, ctx, 100)

		fixture, upstream := newU5GeminiFixture(t, u5GateKey)
		channel := u5GeminiChannel(upstream.URL)
		if err := op.ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		service := u5TestService()
		job := u5SubmitOneItem(t, ctx, service, ownerID, u5GateModel)

		// 普通 Gemini 请求先占住唯一并发位（与 relay 路径同一套准入手法）。
		normal, reason := balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, 0, 0, 0, 0, nil)
		if reason != "" {
			t.Fatalf("the normal request must take the free slot first, got %q", reason)
		}

		worker := NewWorker(service)
		wantBlocked := func(round string) {
			t.Helper()
			if got := fixture.operations(); len(got) != 0 {
				t.Fatalf("%s: the worker reached the upstream while the channel gate was full: %v", round, got)
			}
			// 闸拒绝不是上游失败：状态、尝试与资金全部保持原值，直接留待下一轮。
			stored := reloadBatchImageJob(t, ctx, job.BatchID)
			if stored.Status != model.BatchImageJobStatusQueued || stored.ProviderJobName != "" ||
				stored.HoldAmount != 1 || stored.ChargedAmount != 0 || stored.SettledAt != 0 {
				t.Fatalf("%s: a gate rejection must not move the job: %+v", round, stored)
			}
			if balance := userBalance(t, ctx, ownerID); balance != 99 {
				t.Fatalf("%s: a gate rejection must not move money, balance=%v", round, balance)
			}
			if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 1 {
				t.Fatalf("%s: a gate rejection must not count an attempt, rpm=%d (the occupying request only)", round, rpm)
			}
		}

		worker.RunOnce(ctx)
		wantBlocked("submit")
		worker.RunOnce(ctx)
		wantBlocked("second submit")

		// 释放占位：下一轮提交一次（上传＋创建同属一个 provider 操作）。
		normal.Release()
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create"}) {
			t.Fatalf("after the slot is freed the submit must run once: %v", got)
		}
		stored := reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusSubmitted || stored.ChannelID != channel.ID ||
			stored.ChannelKeyID != channel.Keys[0].ID || stored.ProviderJobName != u5GateJobName {
			t.Fatalf("submit did not keep the task binding: %+v", stored)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 1 {
			t.Fatalf("one submit must take exactly one ticket (upload+create is one operation), rpm=%d", rpm)
		}
		if balance := userBalance(t, ctx, ownerID); balance != 99 {
			t.Fatalf("the hold must still be in place after submit, balance=%v", balance)
		}

		// 普通请求再次占满渠道：这一轮的 Poll 也必须零上游、状态与资金不动。
		normalAgain, reasonAgain := balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, 0, 0, 0, 0, nil)
		if reasonAgain != "" {
			t.Fatalf("the second normal request must take the free slot, got %q", reasonAgain)
		}
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create"}) {
			t.Fatalf("a busy channel must keep poll off the wire: %v", got)
		}
		if blocked := reloadBatchImageJob(t, ctx, job.BatchID); blocked.Status != model.BatchImageJobStatusSubmitted ||
			blocked.ProviderJobName != u5GateJobName || blocked.ChargedAmount != 0 || blocked.SettledAt != 0 {
			t.Fatalf("a gate-rejected poll must not move the job: %+v", blocked)
		}
		if balance := userBalance(t, ctx, ownerID); balance != 99 {
			t.Fatalf("a gate-rejected poll must not move money, balance=%v", balance)
		}

		// 再释放：这一轮的 Poll 才真正发出去，且自己一张票。
		normalAgain.Release()
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create", "poll"}) {
			t.Fatalf("each round must trigger exactly one provider operation: %v", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 2 {
			t.Fatalf("poll must take its own ticket, rpm=%d", rpm)
		}
	})

	// RPM=1 仍要完成 Gemini 的"上传＋创建"，并核对底层跳数：成功窗口内只上传一次。
	t.Run("rpm one still completes one upload and one create", func(t *testing.T) {
		ctx := setupBatchImageServiceTest(t)
		balancer.ResetChannelGates()
		t.Cleanup(balancer.ResetChannelGates)
		ownerID := seedBatchImageUser(t, ctx, 100)

		fixture, upstream := newU5GeminiFixture(t, u5GateKey)
		channel := u5GeminiChannel(upstream.URL)
		channel.RPMLimit = 1
		if err := op.ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		service := u5TestService()
		job := u5SubmitOneItem(t, ctx, service, ownerID, u5GateModel)

		worker := NewWorker(service)
		worker.RunOnce(ctx)
		// RPM=1 不能把一次提交切成"上传过了、创建没名额"：这两跳是**一个**
		// provider 操作，一张票，成功窗口内只上传一次。
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create"}) {
			t.Fatalf("rpm=1 must still complete upload+create in one attempt, got %v", got)
		}
		stored := reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusSubmitted || stored.ProviderJobName != u5GateJobName {
			t.Fatalf("rpm=1 submit did not land: %+v", stored)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 1 {
			t.Fatalf("rpm=%d, want exactly one attempt for one provider operation", rpm)
		}

		// 窗口已经被这一票用掉：下一轮轮询必须零出站（留待下一轮），
		// 绝不能在同一个成功窗口里再上传一次。
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create"}) {
			t.Fatalf("poll under rpm=1 must stay off the wire, got %v", got)
		}
		if again := reloadBatchImageJob(t, ctx, job.BatchID); again.Status != model.BatchImageJobStatusSubmitted {
			t.Fatalf("a gate-rejected poll must keep the job submitted, got %q", again.Status)
		}
	})
}

// TestBatchProviderGateTicketLifecycle 覆盖票的整条生命周期：提交、轮询、取消、
// OpenResult、本地索引、多分片读取后关闭、回调失败、超时，以及结算幂等。
//
// 断言只用三样可观测事实：上游收到了哪些跳、渠道 RPM 窗口里有几张票、并发位有没有
// 还回来（ChannelGateHasRoom）。内部实现换成什么样都不该影响这三样。
func TestBatchProviderGateTicketLifecycle(t *testing.T) {
	t.Run("gemini", func(t *testing.T) {
		ctx := setupBatchImageServiceTest(t)
		balancer.ResetChannelGates()
		t.Cleanup(balancer.ResetChannelGates)
		ownerID := seedBatchImageUser(t, ctx, 100)

		fixture, upstream := newU5GeminiFixture(t, u5GateKey)
		channel := u5GeminiChannel(upstream.URL)
		if err := op.ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		service := u5TestService()
		job := u5SubmitOneItem(t, ctx, service, ownerID, u5GateModel)
		worker := NewWorker(service)

		// 1) 提交：上传 + 创建两跳，整体一票。
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create"}) {
			t.Fatalf("submit hops = %v, want one upload and one create", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 1 {
			t.Fatalf("one submit must take one ticket, rpm=%d", rpm)
		}
		stored := reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusSubmitted || stored.ChannelID != channel.ID ||
			stored.ChannelKeyID != channel.Keys[0].ID || stored.ProviderJobName != u5GateJobName {
			t.Fatalf("submit did not record the upstream binding: %+v", stored)
		}

		// 2) 轮询：一次真实上游操作 = 一票，结果引用落库。
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create", "poll"}) {
			t.Fatalf("poll hops = %v", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 2 {
			t.Fatalf("poll must take its own ticket, rpm=%d", rpm)
		}
		stored = reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusIndexing || stored.ProviderOutputRef != u5GateResultRef {
			t.Fatalf("poll did not move the job to indexing with the result ref: %+v", stored)
		}

		// 3) 索引：读结果（元数据 + 下载两跳）仍是一票；完成后本地有索引行、按成功数结算。
		//    完成后输入对象随原路径清理（不占票）。
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"upload", "create", "poll", "meta", "result", "cleanup"}) {
			t.Fatalf("index hops = %v", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 3 {
			t.Fatalf("one result read must take one ticket, rpm=%d", rpm)
		}
		stored = reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusCompleted || stored.ChargedAmount != 1 || stored.SettledAt == 0 {
			t.Fatalf("completed job must be settled by success count: %+v", stored)
		}
		if balance := userBalance(t, ctx, ownerID); balance != 99 {
			t.Fatalf("balance after completion = %v, want 99", balance)
		}
		item, err := op.BatchImageItemGet(ctx, job.BatchID, "alpha")
		if err != nil || item == nil {
			t.Fatalf("load indexed item: %v", err)
		}
		if item.Status != model.BatchImageItemStatusSuccess || item.ProviderSourceObj != u5GateResultRef ||
			item.SourceLineNumber != 1 {
			t.Fatalf("index row is wrong: %+v", item)
		}

		// 4) 结算幂等：再结一次不改金额、不再退钱。
		if _, err := service.Settle(ctx, stored); err != nil {
			t.Fatalf("second settle: %v", err)
		}
		again := reloadBatchImageJob(t, ctx, job.BatchID)
		if again.ChargedAmount != stored.ChargedAmount || again.SettledAt != stored.SettledAt {
			t.Fatalf("settlement is not idempotent: before=%+v after=%+v", stored, again)
		}
		if balance := userBalance(t, ctx, ownerID); balance != 99 {
			t.Fatalf("a second settle must not move money, balance=%v", balance)
		}

		// 5) OpenResult（单图）：一张票，读完把并发位还回去。
		imageReader, mimeType, err := OpenItemImage(ctx, nil, stored, item)
		if err != nil {
			t.Fatalf("open item image: %v", err)
		}
		data, readErr := io.ReadAll(imageReader)
		if closeErr := imageReader.Close(); closeErr != nil {
			t.Fatalf("close item image: %v", closeErr)
		}
		if readErr != nil {
			t.Fatalf("read item image: %v", readErr)
		}
		if string(data) != u5GateImageBytes || mimeType != "image/png" {
			t.Fatalf("item image = %q (%s)", string(data), mimeType)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 4 {
			t.Fatalf("a single-item read must take one ticket, rpm=%d", rpm)
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("the single-item read did not return its concurrency slot")
		}

		// 6) 回调失败（客户端断开）：票照样归还，回调的错原样透出。
		disconnected := errors.New("fixture client disconnected")
		err = StreamAllImages(ctx, nil, stored, []model.BatchImageItem{*item}, func(ItemImage) error {
			return disconnected
		})
		if !errors.Is(err, disconnected) {
			t.Fatalf("callback error must surface verbatim, got %v", err)
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("a callback failure leaked the concurrency slot")
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 5 {
			t.Fatalf("the aborted stream still counts as one attempt, rpm=%d", rpm)
		}

		// 7) 本地索引里没有可出的图：零上游、零票。
		beforeNoop := balancer.ChannelGateCurrentRPM(channel.ID)
		hopsBeforeNoop := len(fixture.operations())
		if err := StreamAllImages(ctx, nil, stored,
			[]model.BatchImageItem{{CustomID: "alpha", Status: model.BatchImageItemStatusFailed}},
			func(ItemImage) error { return nil }); err != nil {
			t.Fatalf("no-op stream: %v", err)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != beforeNoop {
			t.Fatalf("a stream with nothing to emit must not take a ticket, rpm=%d want %d", rpm, beforeNoop)
		}
		if got := u5OpsSince(fixture.operations(), hopsBeforeNoop); len(got) != 0 {
			t.Fatalf("a stream with nothing to emit must not reach the upstream: %v", got)
		}

		// 8) 超时：上游迟迟不回，ctx 到期 → 打开失败也必须归还并发位
		//    （票已封口，RPM 名额留下——那一跳确实出过门）。
		beforeTimeout := balancer.ChannelGateCurrentRPM(channel.ID)
		fixture.setSlow(true)
		timeoutCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		_, _, err = OpenItemImage(timeoutCtx, nil, stored, item)
		cancel()
		fixture.setSlow(false)
		if err == nil {
			t.Fatal("a timed out result read must fail")
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("a timed out result read leaked the concurrency slot")
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != beforeTimeout+1 {
			t.Fatalf("the timed out read must keep its sealed attempt, rpm=%d want %d", rpm, beforeTimeout+1)
		}

		// 9) 取消：与 worker 的到期取消、handler 的用户取消共用同一条门票边界
		//    （见 internal/server/handlers/batch_image_stream.go 的 cancelBatchImageUpstream）。
		provider, channelCtx, err := DefaultContentResolver(ctx, stored)
		if err != nil {
			t.Fatalf("resolve provider for cancel: %v", err)
		}
		if channelCtx.ChannelID != channel.ID || channelCtx.ChannelKeyID != channel.Keys[0].ID {
			t.Fatalf("content resolver drifted from the task binding: %+v", channelCtx)
		}
		beforeCancel := balancer.ChannelGateCurrentRPM(channel.ID)
		hopsBeforeCancel := len(fixture.operations())
		ticket, err := AcquireChannelTicket(ctx, channelCtx)
		if err != nil {
			t.Fatalf("cancel ticket: %v", err)
		}
		cancelErr := provider.Cancel(ctx, CancelRequest{
			Channel: channelCtx,
			BatchID: stored.BatchID,
			Model:   stored.Model,
			JobName: stored.ProviderJobName,
		})
		ticket.Release()
		if cancelErr != nil {
			t.Fatalf("cancel upstream: %v", cancelErr)
		}
		if got := u5OpsSince(fixture.operations(), hopsBeforeCancel); !reflect.DeepEqual(got, []string{"cancel"}) {
			t.Fatalf("cancel hops = %v, want exactly one", got)
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("the cancel ticket was not returned")
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != beforeCancel+1 {
			t.Fatalf("cancel must take exactly one ticket, rpm=%d want %d", rpm, beforeCancel+1)
		}
	})

	t.Run("vertex", func(t *testing.T) {
		ctx := setupBatchImageServiceTest(t)
		balancer.ResetChannelGates()
		t.Cleanup(balancer.ResetChannelGates)
		ownerID := seedBatchImageUser(t, ctx, 100)

		fixture, upstream := newU5VertexFixture(t)
		account, err := json.Marshal(map[string]string{
			"type":         "service_account",
			"project_id":   "proj",
			"client_email": "svc@proj.iam.gserviceaccount.com",
			"private_key":  testPrivateKeyPEM(t),
			"token_uri":    upstream.URL + "/token",
		})
		if err != nil {
			t.Fatalf("marshal service account: %v", err)
		}
		channel := &model.Channel{
			Name:          "u5-vertex-gate-channel",
			Type:          outbound.OutboundTypeGemini,
			Enabled:       true,
			BaseUrls:      []model.BaseUrl{{URL: upstream.URL}},
			Keys:          []model.ChannelKey{{Enabled: true, ChannelKey: string(account)}},
			MaxConcurrent: 1,
			BatchImage: &model.ChannelBatchImage{
				Provider:  model.BatchImageProviderVertex,
				Models:    []string{u5VertexModel},
				GCSBucket: u5VertexBucket,
				Location:  "global",
			},
		}
		if err := op.ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		service := u5TestService()
		job := u5SubmitOneItem(t, ctx, service, ownerID, u5VertexModel)
		worker := NewWorker(service)

		// 1) 提交：换 token + GCS 上传 + 建作业，三次 HTTP、一张票。
		worker.RunOnce(ctx)
		if got := fixture.operations(); !reflect.DeepEqual(got, []string{"token", "upload", "create"}) {
			t.Fatalf("vertex submit hops = %v, want token+upload+create as one operation", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 1 {
			t.Fatalf("one vertex submit must take one ticket, rpm=%d", rpm)
		}
		stored := reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusSubmitted || stored.ChannelID != channel.ID ||
			stored.ChannelKeyID != channel.Keys[0].ID || stored.ProviderJobName != u5VertexJobName {
			t.Fatalf("vertex submit did not record the upstream binding: %+v", stored)
		}
		if !strings.HasPrefix(stored.ProviderInputRef, "gs://"+u5VertexBucket+"/") ||
			!strings.HasPrefix(stored.ProviderOutputRef, "gs://"+u5VertexBucket+"/") {
			t.Fatalf("vertex refs are not gs:// uris: %+v", stored)
		}

		// 2) 轮询：一票、一次上游。
		hopsBeforePoll := len(fixture.operations())
		worker.RunOnce(ctx)
		if got := u5OpsSince(fixture.operations(), hopsBeforePoll); !reflect.DeepEqual(got, []string{"token", "poll"}) {
			t.Fatalf("vertex poll hops = %v, want token+poll", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != 2 {
			t.Fatalf("vertex poll must take its own ticket, rpm=%d", rpm)
		}
		stored = reloadBatchImageJob(t, ctx, job.BatchID)
		if stored.Status != model.BatchImageJobStatusSubmitted {
			t.Fatalf("a running vertex job must stay submitted, got %q", stored.Status)
		}

		// 3) 多分片读取：列前缀 + 两个分片下载，仍然是**一次**结果读取、一张票；
		//    关闭后并发位归还。
		items := []model.BatchImageItem{
			{CustomID: "alpha", Status: model.BatchImageItemStatusSuccess, SourceLineNumber: 1},
			{CustomID: "beta", Status: model.BatchImageItemStatusSuccess, SourceLineNumber: 2},
		}
		seen := map[string]string{}
		hopsBeforeRead := len(fixture.operations())
		beforeRead := balancer.ChannelGateCurrentRPM(channel.ID)
		if err := StreamAllImages(ctx, nil, stored, items, func(image ItemImage) error {
			seen[image.CustomID] = string(image.Data)
			return nil
		}); err != nil {
			t.Fatalf("vertex multi-shard read: %v", err)
		}
		if seen["alpha"] != u5VertexAlphaBytes || seen["beta"] != u5VertexBetaBytes {
			t.Fatalf("multi-shard read lost images: %v", seen)
		}
		if got := u5OpsSince(fixture.operations(), hopsBeforeRead); !reflect.DeepEqual(got, []string{"token", "list", "shard", "shard"}) {
			t.Fatalf("vertex multi-shard hops = %v, want token+list+two shards in one read", got)
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != beforeRead+1 {
			t.Fatalf("one multi-shard read must take one ticket, rpm=%d want %d", rpm, beforeRead+1)
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("the multi-shard read did not return its concurrency slot")
		}

		// 4) 取消：一票、一次上游，渠道绑定不变。
		provider, channelCtx, err := DefaultContentResolver(ctx, stored)
		if err != nil {
			t.Fatalf("resolve provider for cancel: %v", err)
		}
		if channelCtx.ChannelID != channel.ID || channelCtx.ChannelKeyID != channel.Keys[0].ID {
			t.Fatalf("content resolver drifted from the task binding: %+v", channelCtx)
		}
		hopsBeforeCancel := len(fixture.operations())
		beforeCancel := balancer.ChannelGateCurrentRPM(channel.ID)
		ticket, err := AcquireChannelTicket(ctx, channelCtx)
		if err != nil {
			t.Fatalf("cancel ticket: %v", err)
		}
		cancelErr := provider.Cancel(ctx, CancelRequest{
			Channel: channelCtx,
			BatchID: stored.BatchID,
			Model:   stored.Model,
			JobName: stored.ProviderJobName,
		})
		ticket.Release()
		if cancelErr != nil {
			t.Fatalf("vertex cancel: %v", cancelErr)
		}
		if got := u5OpsSince(fixture.operations(), hopsBeforeCancel); !reflect.DeepEqual(got, []string{"token", "cancel"}) {
			t.Fatalf("vertex cancel hops = %v, want token+cancel", got)
		}
		if !balancer.ChannelGateHasRoom(channel.ID, 1, 0, 0) {
			t.Fatal("the vertex cancel ticket was not returned")
		}
		if rpm := balancer.ChannelGateCurrentRPM(channel.ID); rpm != beforeCancel+1 {
			t.Fatalf("vertex cancel must take exactly one ticket, rpm=%d want %d", rpm, beforeCancel+1)
		}
	})
}
