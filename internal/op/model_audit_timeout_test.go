package op

import "testing"

// 分词器等大请求量探针退役后，AuditTimeoutFor 不再按计划请求数放大：
// 现役三项与退役 ID 都直接沿用调用方口径的 base（缺省/上限由入队与同步接口
// 各自保证）。hlwy 对照共用 30 分钟上限，与本函数无关。
func TestAuditTimeoutForKeepsBaseForActiveProbes(t *testing.T) {
	active := []string{"liveness", "token_delta", "fingerprint"}
	if got := AuditTimeoutFor(active, 300); got != 300 {
		t.Fatalf("active probes must keep base timeout, got %d", got)
	}
	if got := AuditTimeoutFor(nil, 180); got != 180 {
		t.Fatalf("no probes: %d", got)
	}
	if got := AuditTimeoutFor(active, 60); got != 60 {
		t.Fatalf("short base must be kept: %d", got)
	}
	// 退役探针透传不解释：不再有任何加成预算。
	if got := AuditTimeoutFor([]string{"tokenizer_baseline", " tokenizer_id "}, 300); got != 300 {
		t.Fatalf("retired probes must not scale timeout: %d", got)
	}
}

func TestAuditEnqueueStoresTimeout(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	ch := ensureAuditChannel(t, "超时渠道")
	cases := []struct {
		model     string
		probes    []string
		requested int
		want      int
	}{
		{"m-default", nil, 0, AuditDefaultTimeoutSeconds},
		{"m-capped", []string{"liveness"}, 1000, AuditMaxTimeoutSeconds},
		// 现役全集合不再有放大预算：缺省即 300 秒。
		{"m-full", []string{"liveness", "token_delta", "fingerprint"}, 0, AuditDefaultTimeoutSeconds},
		{"m-short", []string{"liveness"}, 60, 60},
	}
	for _, tc := range cases {
		jobID, err := ModelAuditEnqueue(ctx, ModelAuditEnqueueInput{
			ChannelID: ch.ID, Models: []string{tc.model}, Probes: tc.probes, TimeoutSeconds: tc.requested,
		})
		if err != nil {
			t.Fatalf("%s: enqueue: %v", tc.model, err)
		}
		job, _, err := ModelAuditJobDetail(ctx, jobID)
		if err != nil {
			t.Fatal(err)
		}
		if job.TimeoutSeconds != tc.want {
			t.Fatalf("%s: stored timeout = %d, want %d", tc.model, job.TimeoutSeconds, tc.want)
		}
	}
}
