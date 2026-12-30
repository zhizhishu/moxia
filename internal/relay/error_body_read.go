package relay

import (
	"errors"
	"io"
	"net/http"
	"time"
)

// errorBodyReadBudget 是「读上游错误响应体」的硬预算。
//
// 【为什么必须存在】非 2xx 分支要先把错误体读出来做归类（upstream_error.go 靠它判
// user_error / 限流 / 余额不足）。`io.LimitReader` 只限**字节数**、不限**时间**：
// 上游发完状态码和响应头就不再写正文时，裸 `io.ReadAll` 会一直阻塞。实测在
// TestEpisodeNormalSuccessRestores 里卡满数分钟才被包超时打断，goroutine 栈停在
// forward → io.ReadAll。后果是三层叠加的：
//   - relay 协程卡死，本次请求永不返回，用户侧一直转圈；
//   - 它卡在 attempt.forward 里，于是中间件里 `defer op.UserReleaseQuota` 永不执行
//     —— 该用户的在途预留额度被永久占住，余额足够也再也进不来
//     （在途预留见 op.UserCanRelay / UserReleaseQuota）；
//   - 上游健康统计不更新：这次尝试既没记成功也没记失败。
//
// 【为什么默认启用，而不像 upstream_header_timeout 那样默认 0】那个预算卡的是
// 「健康渠道慢一点」，太短会误伤正常的慢渠道，必须由运维显式开启。这里完全不同：
// 状态码**已经收到了**，这已经是一次失败尝试，正文只是用来归类原因的附加信息。
// 不论文档大小，读取都共用这一次等待预算；超过 10s 的沉默说明上游已经坏了，此时
// "拿不到错误体"远好过"请求永远挂住"。所以它是硬上限，不是开关。
//
// 用 var 而不是 const：测试要把它压到毫秒级才能快速验证"卡住"这个行为本身。
var errorBodyReadBudget = 10 * time.Second

// errErrorBodyReadTimeout 表示错误响应体没能在预算内读完。
var errErrorBodyReadTimeout = errors.New("upstream error body read timed out")

// Decode against a private response. gzip.NewReader itself can block on the
// first bytes, so it must share the read deadline. Only the original transport
// is closed on timeout; its decoder belongs to the reader goroutine.
func readErrorBodyFromResponse(resp *http.Response, limit int64) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	body := resp.Body
	local := &http.Response{Header: resp.Header.Clone(), Body: io.NopCloser(body)}
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 2)
	go func() {
		if err := unwrapResponseEncoding(local); err != nil {
			done <- result{nil, err}
			return
		}
		defer local.Body.Close()
		prefix, err := io.ReadAll(io.LimitReader(local.Body, min(limit, upstreamErrorBodyLimit)))
		done <- result{prefix, err}
		if err != nil || len(prefix) < upstreamErrorBodyLimit || limit <= upstreamErrorBodyLimit {
			return
		}
		tail, err := io.ReadAll(io.LimitReader(local.Body, limit-upstreamErrorBodyLimit))
		done <- result{tail, err}
	}()
	timer := time.NewTimer(errorBodyReadBudget)
	defer timer.Stop()
	var first result
	select {
	case first = <-done:
	case <-timer.C:
		go func() { _ = body.Close() }()
		return nil, errErrorBodyReadTimeout
	}
	if first.err != nil || len(first.data) < upstreamErrorBodyLimit || limit <= upstreamErrorBodyLimit {
		return first.data, first.err
	}
	// A slow diagnostic tail must not consume another full failover budget.
	tailTimer := time.NewTimer(300 * time.Millisecond)
	defer tailTimer.Stop()
	select {
	case tail := <-done:
		return append(first.data, tail.data...), tail.err
	case <-timer.C:
	case <-tailTimer.C:
	}
	go func() { _ = body.Close() }()
	return first.data, errErrorBodyReadTimeout
}

// Keep the existing 16 KiB classification input independent from admin evidence.
// Retain one bounded set of failure documents per request, not per retry.
// Read one extra byte to distinguish EOF from an oversized body.
const maxFailureDocumentBytes = 8 << 20

func (c *debugCall) readErrorResponse(resp *http.Response) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil // no read; keep not_read rather than inventing an empty document
	}
	limit := upstreamErrorBodyLimit
	if c != nil && c.rec.ErrorBodyState == "not_read" {
		c.d.mu.Lock()
		limit = max(limit, maxFailureDocumentBytes-c.d.bodyBytes+1)
		c.d.mu.Unlock()
	}
	b, err := readErrorBodyFromResponse(resp, int64(limit))
	c.errorBody(b, err)
	// Do not let incomplete evidence beyond the classification prefix change
	// the retry decision or the public response.
	if len(b) >= upstreamErrorBodyLimit {
		return b[:upstreamErrorBodyLimit:upstreamErrorBodyLimit], nil
	}
	return b, err
}
