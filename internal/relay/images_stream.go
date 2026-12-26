package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

const imagesUpstreamErrorBodyLimit = 16 * 1024

// streamKeepaliveComment 是注入到 Images SSE 透传流的 keepalive 心跳。Images 走
// OpenAI 兼容流，与主路径 handleStreamResponse 的 OpenAI 心跳一致使用 SSE 注释行
// (":\n\n")：合法、被客户端忽略、不污染数据流、也不参与 usage/id 扫描。
var streamKeepaliveComment = []byte(":\n\n")

func proxySSEWithOptions(ctx context.Context, c *gin.Context, respUp *http.Response, firstTokenTimeOutSec int, metrics firstTokenMetrics, options proxySSEOptions) (*imagesUsage, bool, string, error) {
	if ct := respUp.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, imagesUpstreamErrorBodyLimit))
		return nil, false, "", fmt.Errorf("upstream returned non-SSE content-type %q for stream request: %s", adminSafeUpstreamText(ct, options.AuditSecrets...), upstreamBodySummary(string(b), options.AuditSecrets...))
	}

	// 设置 SSE 响应头（与所有首拍共用同一次提交裁决）
	prepareFirstResponseHeaders(c, responseHeadSSE, relayRequestIDString(c))

	type lineResult struct {
		line     []byte
		evidence *passthroughIdentityEvidence
		err      error
		eof      bool
	}

	results := make(chan lineResult, 1)
	// done lets a reader parked on the cap-1 send exit when this consumer returns early
	// (first-token / idle timeout, client disconnect) instead of leaking for the process
	// lifetime — same guard as handleStreamResponse's SSE reader.
	done := make(chan struct{})
	defer close(done)
	safe.SafeGo("images-sse-reader", func() {
		defer close(results)
		br := bufio.NewReaderSize(respUp.Body, 64*1024)
		identity, protectIdentity := passthroughIdentityFor(c)
		for {
			var lines [][]byte
			var err error
			var eventEvidence passthroughIdentityEvidence
			if protectIdentity {
				identity.evidence = &eventEvidence
				lines, err = readIdentitySSEEvent(br, identity, options.StopOnResponsesTerminal)
				if err != nil && !errors.Is(err, io.EOF) {
					err = &passthroughIdentityError{cause: err}
				}
			} else {
				var line []byte
				line, err = readLineLimited(br, maxSSEEventSize)
				if len(line) > 0 {
					lines = [][]byte{line}
				}
			}
			for _, line := range lines {
				select {
				case results <- lineResult{line: line, evidence: &eventEvidence}:
				case <-done:
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					select {
					case results <- lineResult{eof: true}:
					case <-done:
					}
					return
				}
				select {
				case results <- lineResult{err: err}:
				case <-done:
				}
				return
			}
		}
	})

	var firstTokenTimer *time.Timer
	var firstTokenC <-chan time.Time
	if firstTokenTimeOutSec > 0 {
		firstTokenTimer = time.NewTimer(time.Duration(firstTokenTimeOutSec) * time.Second)
		firstTokenC = firstTokenTimer.C
		defer func() {
			if firstTokenTimer != nil {
				firstTokenTimer.Stop()
			}
		}()
	}

	// keepalive 心跳：与主路径 handleStreamResponse 一致，按配置间隔向下游写一个
	// 合法且不污染流的 SSE 注释心跳（OpenAI 兼容流为 ":\n\n"），并 Flush。
	var keepaliveC <-chan time.Time
	var keepaliveTicker *time.Ticker
	keepaliveInterval := currentStreamKeepaliveInterval()
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		keepaliveC = keepaliveTicker.C
		defer keepaliveTicker.Stop()
	}
	// 上游空闲超时：每收到一行 SSE 就 reset；相邻 event 间隔过久则断上游并返回
	// 带 moxia_upstream_stream_timeout 语义的错误（与主路径一致）。
	var dataTimeoutC <-chan time.Time
	var dataTimeoutTimer *time.Timer
	dataIntervalTimeout := currentStreamDataIntervalTimeout()
	if dataIntervalTimeout > 0 {
		dataTimeoutTimer = time.NewTimer(dataIntervalTimeout)
		dataTimeoutC = dataTimeoutTimer.C
		defer dataTimeoutTimer.Stop()
	}
	resetDataTimeout := func() {
		if dataTimeoutTimer == nil {
			return
		}
		if !dataTimeoutTimer.Stop() {
			select {
			case <-dataTimeoutTimer.C:
			default:
			}
		}
		dataTimeoutTimer.Reset(dataIntervalTimeout)
	}

	var (
		firstWrite        = true
		currentEvent      string
		completedScanner  = newUsageScannerT2()
		idScanner         = newResponsesIDScanner()
		stopAfterBoundary bool
		// responsesTerminalSeen 记 Responses/compact 流是否真的收到过终态事件；
		// StopOnResponsesTerminal 开启时，只有开场 ID 后 EOF 不得按成功收尾。
		responsesTerminalSeen bool
		// failedTerminalPayload 记上游 response.failed 终态帧原文：流正常收尾后按失败记账。
		failedTerminalPayload []byte
		lastWriteAt           = time.Now()
		// pendingShell 是扣在本地、尚未写下游的行组：event: 外壳，加上它后面还没被
		// data 行确认的注释行/空行（见下面的 HoldEventShell 说明）。换候选时直接丢掉：
		// 没写出去就没有「半个 opener」；这个候选活下来（后面来了 data）时，它按原顺序
		// 接到那一帧前面透传 —— 扣的只是**被放弃候选**的未完成事件，不是候选自己的 opener。
		pendingShell [][]byte
		// pendingShellBytes 跟着 pendingShell 一起记：上游可以一直发外壳不发 data，
		// 攒到 imagesSSEFrameFlushBytes 就不再扣（上限保护，见下面的 flushFrame），绝不无限占内存。
		pendingShellBytes int
		// frame 是「按完整帧判错」用的缓冲（报告 M2 返工 2/3，见下面的 frameMode）。
		frame imagesSSEFrame
	)

	// frameMode：按完整 SSE 帧处理（图片链 + raw/compact）。
	//
	// 错误识别+脱敏先于终态判断和写出（Fusion 三轮高危 2）：StopOnResponsesTerminal 只是
	// 「读到终态行就收尾」，与「攒满一帧判是不是上游错误」不冲突——终态行照样按行识别、
	// 帧边界照样收尾，但任何一帧在写出前都必须先过错误判定。两选项同开不再退回逐行 flush
	// （旧退回会让 responses/compact 的错误帧原样下写、绕过 clientSafeUpstreamMessage）。
	frameMode := options.RedactUpstreamErrorEvents

	// requireResponsesTerminal rejects a Responses/compact stream that ended at
	// EOF without any terminal event (e.g. only an opening response id). The
	// caller must not treat that as success, save an owner, or commit turn-state.
	requireResponsesTerminal := func() error {
		if !options.StopOnResponsesTerminal || responsesTerminalSeen {
			return nil
		}
		return &localRelayError{
			status:   http.StatusBadGateway,
			code:     upstreamStreamTruncatedCode,
			strategy: "stream_missing_terminal;upstream_forwarded=true",
			message:  upstreamStreamTruncatedMessage,
		}
	}

	// emitLines 把一组已经决定要写的行写给下游，并做与逐行版完全一致的记账：
	// 写失败 = 客户端已经断了（按「已提交」收口，不再换候选）；写过 data 承载行才算
	// DownstreamCommit / 首字时间（心跳注释、event: 外壳、空行都不算内容）。
	emitLines := func(lines [][]byte, carriesContent, commit bool) error {
		var writeErr error
		for _, outLine := range lines {
			if _, werr := c.Writer.Write(outLine); werr != nil {
				writeErr = werr
				break
			}
		}
		if writeErr != nil {
			recordDownstreamCommitIfSupported(metrics)
			return writeErr
		}
		c.Writer.Flush()
		lastWriteAt = time.Now()
		if !commit && !carriesContent {
			return nil
		}
		recordDownstreamCommitIfSupported(metrics)
		if !carriesContent {
			return nil
		}
		if firstWrite {
			if metrics != nil {
				metrics.SetFirstTokenTime(time.Now())
			}
			firstWrite = false
			if firstTokenTimer != nil {
				if !firstTokenTimer.Stop() {
					select {
					case <-firstTokenTimer.C:
					default:
					}
				}
				firstTokenTimer = nil
				firstTokenC = nil
			}
		}
		return nil
	}

	// endStreamOnUpstreamError 判定整帧是不是上游错误帧；是就写**一帧**安全错误并结束这条流
	// （报告 M2 返工 3）。返回非 nil 表示流到此为止，调用方直接把返回值交给主链：主链按失败
	// 记账（不计成功、不计费），writeImagesStreamFailure 认得这个哨兵、不再补第二帧。
	endStreamOnUpstreamError := func(eventName string, payload []byte) error {
		diagnostic, isUpstreamError := imagesSSEErrorPayload(eventName, payload)
		if !isUpstreamError {
			return nil
		}
		// 原始诊断只进内部日志（按 pack-1128 口径原文保留），客户端只拿打码后的一句。
		log.Warnf("images upstream stream error event: event=%q message=%s", adminSafeUpstreamText(eventName, options.AuditSecrets...), upstreamBodySummary(diagnostic, options.AuditSecrets...))
		safeFrame := [][]byte{imagesSSESafeErrorLine(diagnostic, options.clientScope()), []byte("\n")}
		if err := emitLines(safeFrame, false, true); err != nil {
			return err
		}
		_ = respUp.Body.Close()
		return &upstreamStreamFrameError{diagnostic: diagnostic, payload: string(payload)}
	}

	// flushFrame 把扣着的整帧交给下游。帧边界（空行）/缓冲上限/上游 EOF 三处都走这里；
	// frameMode 下先判整帧是不是上游错误，是就不再写原文、只写一帧安全错误并结束流。
	//
	// 「未完成事件」（只有 event: 外壳与它后面的注释行/空行，还没有一条 data 行确认它，
	// 报告 M2 返工 2）按**扣留**而不是丢弃处理：
	//   - 还没交出真内容（firstWrite，这个候选随时可能被换掉）：这个事件名一行都不写下游，
	//     先连同它带着的注释行/空行一起扣在 pendingShell 里等 data 行；换候选时本次尝试
	//     直接返回，扣着的整组随调用栈丢掉，客户端那边不存在「半个 opener」；
	//   - 这个候选活下来（后面某帧来了 data）：扣着的行按原顺序接到那一帧前面原样透传 ——
	//     被选中的服务候选自己的 opener（哪怕中间夹了注释行/空行）一个字节都不少；
	//   - 已经交出真内容（!firstWrite，这个候选就是服务候选、不可能再换）：事件外壳一律
	//     原样透传，不再扣也不再丢（报告 M2 返工 3）。
	// 不带事件名的帧（上游心跳注释、空行）不属于事件外壳，任何时候都直通。
	// 只有攒到 imagesSSEFrameFlushBytes（上游一直发外壳不发 data）时才按旧口径整组丢掉。
	observePayload := func(eventName string, payload []byte) bool {
		if options.ScanAllData || eventName == "image_generation.completed" || bytes.Contains(payload, []byte(`"type":"image_generation.completed"`)) {
			completedScanner.Feed(payload)
		}
		if options.CaptureResponsesID {
			idScanner.FeedJSONPayload(payload)
		}
		payloadTerminal := responsesSSETerminalPayload("", payload)
		eventTerminal := responsesSSETerminalPayload(eventName, payload)
		if responsesSSEFailedPayload(eventName, payload) && failedTerminalPayload == nil {
			failedTerminalPayload = append([]byte(nil), payload...)
		}
		if options.StopOnResponsesTerminal && (payloadTerminal || eventTerminal) {
			responsesTerminalSeen = true
			stopAfterBoundary = true
			return true
		}
		return false
	}

	flushFrame := func() error {
		if frame.empty() {
			return nil
		}
		carriesPayload := len(frame.data) > 0
		if frame.pendingEvent() && firstWrite {
			pendingShell = append(pendingShell, frame.lines...)
			pendingShellBytes += frame.size
			frame.reset()
			if pendingShellBytes < imagesSSEFrameFlushBytes() {
				return nil
			}
			// 上限保护：上游一直发外壳不发 data（攒到 1MB 的 event:/注释行）就不再扣了 ——
			// 按旧口径整组丢掉：未确认的事件名在换家之前绝不写下游（宁可丢名字，不可漏半个
			// opener），也不无限占内存。「服务候选 opener 必须透传」说的是正常帧形状，
			// 攒到 1MB 外壳还没有一字节 data 的上游已经不是在发图片事件了。
			pendingShell, pendingShellBytes = nil, 0
			return nil
		}
		lines := append(append([][]byte(nil), pendingShell...), frame.lines...)
		pendingShell, pendingShellBytes = nil, 0
		emitContent, emitCommit := carriesPayload, carriesPayload
		if frameMode && carriesPayload {
			payload := frame.payload()
			observePayload(frame.event, payload)
			emitContent = ssePayloadCarriesMeaningfulContent(frame.event, payload)
			if responsesSSEFailedPayload(frame.event, payload) {
				failedTerminalPayload = payload
				stopAfterBoundary = options.StopOnResponsesTerminal
				lines = sanitizeResponsesFailedFrameLines(payload, options.clientScope())
				emitContent = false
			} else if err := endStreamOnUpstreamError(frame.event, payload); err != nil {
				frame.reset()
				return err
			}
		}
		frame.reset()
		return emitLines(lines, emitContent, emitCommit)
	}

	for {
		select {
		case <-ctx.Done():
			log.Infof("client disconnected, stopping stream")
			_ = respUp.Body.Close()
			if err := ctx.Err(); err != nil {
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), fmt.Errorf("client disconnected during stream: %w", err)
			}
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), errors.New("client disconnected during stream")

		case <-firstTokenC:
			log.Warnf("first token timeout (%ds), switching channel", firstTokenTimeOutSec)
			_ = respUp.Body.Close()
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), newFirstTokenTimeoutError(firstTokenTimeOutSec)

		case <-keepaliveC:
			// 仅在距离上次下游写入已超过一个心跳间隔时才注入，避免与正常数据流叠加；
			// 注释心跳不参与 usage/id 扫描，也不改 firstWrite/firstToken 计时。
			if time.Since(lastWriteAt) >= keepaliveInterval {
				if _, werr := c.Writer.Write(streamKeepaliveComment); werr != nil {
					// 客户端已经断了：这条尝试按「已提交」收口（不要再拿下一个候选重复生图）。
					// 第二返回值只是「写过字节」，判官读的是 recordDownstreamCommit 标记 ——
					// 不在这里补一刀，committed 还是 false，收尾就会为一个死掉的下游再打一次上游
					// （一次可计费的生图）。
					recordDownstreamCommitIfSupported(metrics)
					return completedScanner.Usage(), true, idScanner.ID(), werr
				}
				c.Writer.Flush()
				lastWriteAt = time.Now()
			}

		case <-dataTimeoutC:
			log.Warnf("stream data interval timeout (%s), closing upstream stream", dataIntervalTimeout)
			_ = respUp.Body.Close()
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &localRelayError{
				status:   http.StatusGatewayTimeout,
				code:     "moxia_upstream_stream_timeout",
				strategy: "stream_data_interval_timeout;upstream_forwarded=true",
				message:  fmt.Sprintf("upstream stream timed out waiting for SSE event (%s)", dataIntervalTimeout),
			}

		case r, ok := <-results:
			if !ok {
				// 上游读完了（reader 关掉了 channel）：先把扣在本地、还没到帧边界的整帧处理掉
				// （错误帧也可能就是最后一行，报告 M2 返工 3），再按原口径收尾。
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if failedTerminalPayload != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
				}
				if err := requireResponsesTerminal(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
			}
			if r.eof {
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if failedTerminalPayload != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
				}
				if err := requireResponsesTerminal(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
			}
			if r.err != nil {
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), fmt.Errorf("failed to read stream line: %w", r.err)
			}
			// 收到一行上游 SSE：重置空闲超时（与主路径 resetDataTimeout 一致）。
			resetDataTimeout()

			if identity, enabled := passthroughIdentityFor(c); enabled && identity.evidence != nil && r.evidence != nil {
				if identity.evidence.Model == "" {
					identity.evidence.Model = r.evidence.Model
				}
				if identity.evidence.Fingerprint == "" {
					identity.evidence.Fingerprint = r.evidence.Fingerprint
				}
			}
			line := r.line
			trimmed := bytes.TrimRight(line, "\r\n")
			terminalPayloadLine := false
			lineCarriesPayload := bytes.HasPrefix(trimmed, []byte("data:"))
			lineCarriesContent := false
			if len(trimmed) == 0 {
				// 空行：事件边界
				currentEvent = ""
			} else if bytes.HasPrefix(trimmed, []byte("event:")) {
				currentEvent = strings.TrimSpace(string(trimmed[len("event:"):]))
			} else if lineCarriesPayload && !frameMode {
				// frameMode 在完整帧拼好多行 data 后再统一判定终态/ID/usage。
				payload := bytes.TrimSpace(trimmed[len("data:"):])
				lineCarriesContent = ssePayloadCarriesMeaningfulContent(currentEvent, payload)
				terminalPayloadLine = observePayload(currentEvent, payload)
			}

			// 报告 M2（返工 2/3）：图片链按**完整 SSE 帧**处理。
			//   - event: 行与它后面的注释行/空行在 data 行确认之前都属于同一个未完成事件：
			//     整组扣在本地（flushFrame 里的 pendingShell），候选被换掉时一条都没写过，
			//     客户端那边不存在「半个 opener」；候选活下来就随后面那一帧原样透传
			//     （服务候选自己的 opener 一定要到客户端）；
			//   - data 行也不单独 flush：一整帧（event: + 注释 + 一条或多条 data 行直到空行）
			//     攒齐之后才判定它是不是上游错误帧 —— 错误帧因此可以没有事件名、可以被拆成
			//     多行，判定之后也只写**一帧**安全错误并结束这条流（不再读到 EOF 记成功）。
			if frameMode {
				frame.add(trimmed, line)
				// 帧边界（空行）才写：整帧攒齐、完成错误判定之后才放行。攒到缓冲上限
				// 既不是帧边界也不能判定——未识别的半帧**绝不写出**（Fusion 三轮中危 3：
				// 上游可以把一帧错误 JSON 拖过上限，提前写出就把原文漏给了客户端），
				// 按安全终止处理：一帧通用安全错误 + 结束这条流按失败记。
				if len(trimmed) != 0 && frame.size < imagesSSEFrameFlushBytes() {
					continue
				}
				if len(trimmed) != 0 {
					log.Warnf("images upstream SSE frame exceeded %d bytes without a frame boundary; terminating stream safely", imagesSSEFrameFlushBytes())
					safeFrame := [][]byte{imagesSSESafeErrorLine("", options.clientScope()), []byte("\n")}
					_ = emitLines(safeFrame, false, true)
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), errImagesUpstreamErrorFrame
				}
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if stopAfterBoundary {
					// frameMode 下的终态收尾（Fusion 三轮回归）：终态帧已经整帧写好，
					// 与逐行路径同口径在这里截断，不再等上游后续字节。
					_ = respUp.Body.Close()
					if failedTerminalPayload != nil {
						return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
					}
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
				continue
			}

			// 报告 M2（返工 2）：event: 行与它后面的注释行/空行在 data 行确认之前都属于
			// 同一个未完成事件，一起扣在本地；换候选时整组丢弃。直接 flush 出去的后果是
			// 下游留下半个 opener：前一个渠道的 event: 名会套到后一个渠道的 data 上。
			if options.HoldEventShell && imagesSSEPendingEventLine(trimmed, len(pendingShell) > 0) {
				pendingShell = append(pendingShell, append([]byte(nil), line...))
				continue
			}
			outLines := pendingShell
			pendingShell = nil
			outLines = append(outLines, line)
			if err := emitLines(outLines, lineCarriesContent, lineCarriesPayload); err != nil {
				// 下游已写不动（客户端断了）：这不再是「还能换家」的现场——重试只会把同一
				// 请求再发一次上游。按已提交上报（与改动前 return true 的行为一致）。
				return completedScanner.Usage(), true, idScanner.ID(), err
			}
			if stopAfterBoundary {
				if len(trimmed) == 0 {
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
				if terminalPayloadLine {
					if _, werr := c.Writer.Write([]byte("\n")); werr != nil {
						return completedScanner.Usage(), true, idScanner.ID(), werr
					}
					c.Writer.Flush()
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
			}
		}
	}
}
