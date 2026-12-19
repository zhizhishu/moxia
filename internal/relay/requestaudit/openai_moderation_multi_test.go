package requestaudit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// openai_moderation_multi_test.go — 多图审查的形状/合并/短路/未审矩阵（mock 记账，不打上游）。

// multiImageURL 造一张合法 base64 的 data URL（提取路径只要求 data:image/*;base64,）。
func multiImageURL(index int) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("multi-image-fixture-%d", index)))
}

// multiImageBody 造一条 chat 请求：最新一轮用户内容 = 可选文本 + count 张 data URL 图。
func multiImageBody(t *testing.T, text string, count int) []byte {
	t.Helper()
	parts := make([]map[string]any, 0, count+1)
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for i := 0; i < count; i++ {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": multiImageURL(i)}})
	}
	body, err := json.Marshal(map[string]any{
		"model":    "gpt-fixture",
		"messages": []map[string]any{{"role": "user", "content": parts}},
	})
	if err != nil {
		t.Fatalf("marshal fixture body: %v", err)
	}
	return body
}

// multiImageBarrier 证明批次真的并发（超时记失败并返回错误：串行实现快速失败，不挂死）。
type multiImageBarrier struct {
	expected int
	timeout  time.Duration

	mu       sync.Mutex
	arrived  int
	failures int
	release  chan struct{}
}

func newMultiImageBarrier(expected int) *multiImageBarrier {
	return &multiImageBarrier{expected: expected, timeout: 2 * time.Second, release: make(chan struct{})}
}

func (b *multiImageBarrier) wait(ctx context.Context) error {
	b.mu.Lock()
	b.arrived++
	arrived, release := b.arrived, b.release
	if arrived == b.expected {
		close(release)
	}
	b.mu.Unlock()
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		select {
		case <-release:
			return nil
		default:
			return ctx.Err()
		}
	case <-timer.C:
		b.mu.Lock()
		b.failures++
		b.mu.Unlock()
		return fmt.Errorf("moderation batches are not concurrent: %d of %d arrived within %s", arrived, b.expected, b.timeout)
	}
}

// multiImageFixture 是并发安全的 mock caller：记录每批输入副本与返回值，可选过屏障。
type multiImageFixture struct {
	reply   func(ctx context.Context, batch ModerationInput) (*ModerationResult, bool, error)
	barrier *multiImageBarrier

	mu       sync.Mutex
	inputs   []ModerationInput
	results  []*ModerationResult
	canceled map[string]error // 图 -> 该批返回时 ctx 的错误（证明短路真的取消了下游）
}

func (f *multiImageFixture) caller() OpenAIModerationCaller {
	return func(ctx context.Context, channelID int, model string, input ModerationInput) (*ModerationResult, bool, error) {
		if f.barrier != nil {
			if err := f.barrier.wait(ctx); err != nil {
				return nil, true, err
			}
		}
		result, called, err := f.reply(ctx, input)
		f.mu.Lock()
		f.inputs = append(f.inputs, ModerationInput{Text: input.Text, Images: slices.Clone(input.Images)})
		f.results = append(f.results, result)
		if ctxErr := ctx.Err(); ctxErr != nil && len(input.Images) > 0 {
			if f.canceled == nil {
				f.canceled = map[string]error{}
			}
			f.canceled[input.Images[0]] = ctxErr
		}
		f.mu.Unlock()
		return result, called, err
	}
}

// snapshot 取并发安全快照：记录顺序是返回顺序，不是批次顺序。
func (f *multiImageFixture) snapshot() ([]ModerationInput, []*ModerationResult, map[string]error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	canceled := make(map[string]error, len(f.canceled))
	for image, err := range f.canceled {
		canceled[image] = err
	}
	return slices.Clone(f.inputs), slices.Clone(f.results), canceled
}

// multiImagePass 是「该类别低分、成功」的返回值。
func multiImagePass(score float64) func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
	return func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
		return &ModerationResult{Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": score}}, true, nil
	}
}

func multiImageConfig(thresholds map[string]float64) *Config {
	return &Config{Enabled: true, OpenAI: &OpenAIConfig{
		ChannelID: 7, Model: "omni-moderation-latest", CategoryThresholds: thresholds,
	}}
}

func multiImageAudit(t *testing.T, ctx context.Context, fixture *multiImageFixture, cfg *Config, body []byte) Outcome {
	t.Helper()
	return NewAuditor(nil, fixture.caller()).AuditRequest(ctx, cfg, 0, "", RequestInput{Body: body})
}

func multiImageOpenAIMethod(t *testing.T, out Outcome) MethodOutcome {
	t.Helper()
	for _, method := range out.Methods {
		if method.Method == MethodOpenAI {
			return method
		}
	}
	t.Fatalf("no openai method in %+v", out.Methods)
	return MethodOutcome{}
}

func multiImageBatch(t *testing.T, inputs []ModerationInput, image string) ModerationInput {
	t.Helper()
	for _, batch := range inputs {
		if slices.Contains(batch.Images, image) {
			return batch
		}
	}
	t.Fatalf("no batch carried %s: %+v", image, inputs)
	return ModerationInput{}
}

func multiImageFinding(t *testing.T, out Outcome, ruleID string) Finding {
	t.Helper()
	for _, finding := range out.Findings {
		if finding.RuleID == ruleID {
			return finding
		}
	}
	t.Fatalf("findings = %+v, want %s", out.Findings, ruleID)
	return Finding{}
}

// 提取路径先确认一遍：一条 body 里的多张图按顺序进 Images，超过上限的图截断并记原因。
func TestMultiImageExtractionKeepsImageOrderAndLimit(t *testing.T) {
	got := extractModerationInput(RequestInput{Body: multiImageBody(t, "five screenshots", 5)})
	if got.Text != "five screenshots" || len(got.Images) != maxModerationImagesPerRequest {
		t.Fatalf("text=%q images=%d, want the text plus %d images", got.Text, len(got.Images), maxModerationImagesPerRequest)
	}
	for i, image := range got.Images {
		if image != multiImageURL(i) {
			t.Fatalf("image %d = %q, want %q", i, image, multiImageURL(i))
		}
	}
	if !slices.Contains(got.Uncovered, uncoveredImagesOverLimit) {
		t.Fatalf("a truncated image must leave a coverage reason: %+v", got.Uncovered)
	}
}

// (a)(b) 0/1 张图：仍是老的单次调用，不拆批、不重排文本与图。
func TestMultiImageSingleCallPaths(t *testing.T) {
	for _, tc := range []struct {
		name   string
		text   string
		images int
	}{
		{"text only", "hello fixture text", 0},
		{"text with one image", "describe this screenshot", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &multiImageFixture{reply: multiImagePass(0.01)}
			out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
				multiImageBody(t, tc.text, tc.images))
			inputs, _, _ := fixture.snapshot()
			if len(inputs) != 1 {
				t.Fatalf("calls = %d, want exactly the old single call", len(inputs))
			}
			wantImages := make([]string, 0, tc.images)
			for i := 0; i < tc.images; i++ {
				wantImages = append(wantImages, multiImageURL(i))
			}
			if inputs[0].Text != tc.text || !slices.Equal(inputs[0].Images, wantImages) {
				t.Fatalf("batch = %+v, want %q with %v", inputs[0], tc.text, wantImages)
			}
			if method := multiImageOpenAIMethod(t, out); !method.Audited || method.Blocked || len(method.Uncovered) != 0 {
				t.Fatalf("openai method = %+v, want an audited pass with full coverage", method)
			}
		})
	}
}

// (c) 两张图、第二张违规：一批一图，文本只跟第一张走；结论是拦，命中 openai:violence。
func TestMultiImageSecondImageBlocks(t *testing.T) {
	violating := multiImageURL(1)
	fixture := &multiImageFixture{reply: func(_ context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
		score := 0.1
		if batch.Images[0] == violating {
			score = 0.8
		}
		return &ModerationResult{Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": score}}, true, nil
	}}
	out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
		multiImageBody(t, "two screenshots", 2))
	inputs, _, _ := fixture.snapshot()
	if len(inputs) != 2 {
		t.Fatalf("calls = %d, want one call per image", len(inputs))
	}
	first := multiImageBatch(t, inputs, multiImageURL(0))
	if first.Text != "two screenshots" || !slices.Equal(first.Images, []string{multiImageURL(0)}) {
		t.Fatalf("batch 1 = %+v, want the text with image 1 only", first)
	}
	second := multiImageBatch(t, inputs, multiImageURL(1))
	if second.Text != "" || !slices.Equal(second.Images, []string{multiImageURL(1)}) {
		t.Fatalf("batch 2 = %+v, want image 2 with no duplicated text", second)
	}
	if !out.Blocked {
		t.Fatalf("the second image violates 0.5, want blocked: %+v", out)
	}
	method := multiImageOpenAIMethod(t, out)
	if !method.Blocked || !slices.Equal(method.Categories, []string{"violence"}) {
		t.Fatalf("openai method = %+v", method)
	}
	if finding := multiImageFinding(t, out, "openai:violence"); finding.Probability != 0.8 || finding.Method != MethodOpenAI {
		t.Fatalf("finding = %+v, want openai:violence at 0.8", finding)
	}
}

// (d) 四张图：屏障证明批次同时在飞；分数逐键最大合并（拦截取 0.9），阈值 0.95 时不拦。
func TestMultiImageFourBatchesRunConcurrentlyAndMergeScores(t *testing.T) {
	scores := map[string]float64{
		multiImageURL(0): 0.1, multiImageURL(1): 0.6, multiImageURL(2): 0.9, multiImageURL(3): 0.3,
	}
	reply := func(_ context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
		return &ModerationResult{
			Categories:     map[string]bool{"violence": false},
			CategoryScores: map[string]float64{"violence": scores[batch.Images[0]]},
		}, true, nil
	}
	for _, tc := range []struct {
		name      string
		threshold float64
		blocked   bool
	}{{"blocks above 0.5", 0.5, true}, {"passes above every score", 0.95, false}} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &multiImageFixture{reply: reply, barrier: newMultiImageBarrier(4)}
			out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": tc.threshold}),
				multiImageBody(t, "four screenshots", 4))
			if failures := fixture.barrier.failures; failures != 0 {
				t.Fatalf("the batches never met in flight (%d barrier timeouts): they must run concurrently", failures)
			}
			inputs, results, _ := fixture.snapshot()
			if len(inputs) != 4 {
				t.Fatalf("calls = %d, want one per image", len(inputs))
			}
			method := multiImageOpenAIMethod(t, out)
			if out.Blocked != tc.blocked || method.Blocked != tc.blocked {
				t.Fatalf("blocked = %t/%t, want %t: %+v", out.Blocked, method.Blocked, tc.blocked, out)
			}
			// 调用方给的分数 map 不得被合并改写：每批仍只有自己那一个分数。
			seen := make([]float64, 0, 4)
			for _, result := range results {
				if len(result.CategoryScores) != 1 {
					t.Fatalf("merge mutated the caller's score map: %+v", result.CategoryScores)
				}
				seen = append(seen, result.CategoryScores["violence"])
			}
			slices.Sort(seen)
			if !slices.Equal(seen, []float64{0.1, 0.3, 0.6, 0.9}) {
				t.Fatalf("caller score maps = %v; merging must not overwrite them", seen)
			}
			if !tc.blocked {
				if !method.Audited || len(method.Uncovered) != 0 || len(out.Findings) != 0 {
					t.Fatalf("openai method = %+v, want an audited pass with no uncovered images", method)
				}
				return
			}
			if !method.Audited || len(method.Uncovered) != 0 {
				t.Fatalf("openai method = %+v, want the merged block", method)
			}
			if finding := multiImageFinding(t, out, "openai:violence"); finding.Probability != 0.9 {
				t.Fatalf("finding = %+v, want the max of the per-image scores (0.9)", finding)
			}
		})
	}
}

// (e) 五张图：只审前 4 张，第 5 张记未审原因；结论仍是 pass 且带原因。
func TestMultiImageTruncatesToFourImages(t *testing.T) {
	fixture := &multiImageFixture{reply: multiImagePass(0.1)}
	out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
		multiImageBody(t, "five screenshots", 5))
	inputs, _, _ := fixture.snapshot()
	if len(inputs) != maxModerationImagesPerRequest {
		t.Fatalf("calls = %d, want %d", len(inputs), maxModerationImagesPerRequest)
	}
	var audited []string
	for _, batch := range inputs {
		audited = append(audited, batch.Images...)
	}
	want := make([]string, 0, maxModerationImagesPerRequest)
	for i := 0; i < maxModerationImagesPerRequest; i++ {
		want = append(want, multiImageURL(i))
	}
	slices.Sort(audited)
	slices.Sort(want)
	if !slices.Equal(audited, want) {
		t.Fatalf("audited images = %v, want the first four", audited)
	}
	method := multiImageOpenAIMethod(t, out)
	if !method.Audited || method.Blocked || out.Blocked {
		t.Fatalf("method = %+v outcome blocked=%t, want an audited pass", method, out.Blocked)
	}
	if !slices.Contains(method.Uncovered, uncoveredImagesOverLimit) {
		t.Fatalf("uncovered = %v, want %q", method.Uncovered, uncoveredImagesOverLimit)
	}
	if !strings.Contains(method.Reason, uncoveredImagesOverLimit) || !strings.Contains(out.Reason, uncoveredImagesOverLimit) {
		t.Fatalf("reasons = %q / %q, want the coverage limit spelled out", method.Reason, out.Reason)
	}
}

// (f) 部分失败：一张 429、一张等到父 ctx 截止；审过的那张算数，两张都逐条记未审。
func TestMultiImagePartialFailureKeepsSuccessfulBatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	slow := multiImageURL(2)
	fixture := &multiImageFixture{reply: func(batchCtx context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
		switch batch.Images[0] {
		case multiImageURL(1):
			return nil, true, errors.New("moderations upstream status 429")
		case slow:
			<-batchCtx.Done()
			return nil, true, batchCtx.Err()
		}
		return &ModerationResult{Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": 0.1}}, true, nil
	}}
	out := multiImageAudit(t, ctx, fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
		multiImageBody(t, "three screenshots", 3))
	method := multiImageOpenAIMethod(t, out)
	if out.Blocked || !method.Audited || !method.Called {
		t.Fatalf("method = %+v outcome blocked=%t, want a called audited pass", method, out.Blocked)
	}
	for _, want := range []string{
		"image 2 not audited: moderations upstream status 429",
		"image 3 not audited: context deadline exceeded",
	} {
		if !slices.Contains(method.Uncovered, want) {
			t.Fatalf("uncovered = %v, want %q", method.Uncovered, want)
		}
		if !strings.Contains(method.Reason, want) {
			t.Fatalf("reason = %q, want %q", method.Reason, want)
		}
	}
	if strings.Contains(method.Reason, "text and") {
		t.Fatalf("reason = %q: the text went with the audited first image", method.Reason)
	}
}

// (g) 每批都失败：整体按错误上报，不假装通过，也不留半截「未审图」原因。
func TestMultiImageAllBatchesFail(t *testing.T) {
	fixture := &multiImageFixture{reply: func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
		return nil, true, errors.New("moderations upstream status 429")
	}}
	out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
		multiImageBody(t, "two screenshots", 2))
	method := multiImageOpenAIMethod(t, out)
	if method.Audited || !method.Called || method.Reason == "" {
		t.Fatalf("method = %+v, want a called, unaudited method with a reason", method)
	}
	if !strings.Contains(method.Reason, "all 2 image batches failed") {
		t.Fatalf("reason = %q, want every failed batch named", method.Reason)
	}
	if out.Audited || out.Blocked || out.Reason == "" {
		t.Fatalf("outcome = %+v, want fail-open (unaudited, not blocked) with a reason", out)
	}
	if len(method.Uncovered) != 0 {
		t.Fatalf("uncovered = %v: a total failure is an error, not per-image coverage", method.Uncovered)
	}
}

// (h) 早期短路：第一张就命中 → 取消共享 ctx，等着的两张被取消；不记「未审」。
func TestMultiImageCoverageSurvivesBlock(t *testing.T) {
	fixture := &multiImageFixture{reply: func(_ context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
		switch batch.Images[0] {
		case multiImageURL(0):
			return nil, true, errors.New("429")
		case multiImageURL(1):
			return &ModerationResult{Categories: map[string]bool{"other": false}}, true, nil
		default:
			return &ModerationResult{CategoryScores: map[string]float64{"violence": 0.9}}, true, nil
		}
	}}
	out := multiImageAudit(t, t.Context(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}), multiImageBody(t, "", 3))
	if !out.Blocked || !strings.Contains(out.Reason, "image 1 not audited: 429") || !strings.Contains(out.Reason, "image 2 uncovered categories: violence") {
		t.Fatalf("block erased independent coverage gaps: %+v", out)
	}
}

func TestMultiImageBlockCancelsRemainingBatches(t *testing.T) {
	hit := multiImageURL(0)
	fixture := &multiImageFixture{reply: func(batchCtx context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
		if batch.Images[0] == hit {
			return &ModerationResult{
				Categories:     map[string]bool{"violence": true},
				CategoryScores: map[string]float64{"violence": 0.9},
			}, true, nil
		}
		<-batchCtx.Done()
		return nil, true, batchCtx.Err()
	}}
	started := time.Now()
	out := multiImageAudit(t, context.Background(), fixture, multiImageConfig(map[string]float64{"violence": 0.5}),
		multiImageBody(t, "three screenshots", 3))
	elapsed := time.Since(started)
	if !out.Blocked {
		t.Fatalf("want blocked: %+v", out)
	}
	if elapsed >= time.Second {
		t.Fatalf("took %s: a hit must cancel the remaining batches instead of waiting out the budget", elapsed)
	}
	method := multiImageOpenAIMethod(t, out)
	if !method.Blocked || len(method.Uncovered) != 0 {
		t.Fatalf("method = %+v, want a block with no not-audited notes", method)
	}
	_, _, canceled := fixture.snapshot()
	for _, image := range []string{multiImageURL(1), multiImageURL(2)} {
		if err := canceled[image]; !errors.Is(err, context.Canceled) {
			t.Fatalf("batch %s saw %v, want a canceled context", image, err)
		}
	}
}
