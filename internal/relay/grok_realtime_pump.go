package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// runGrokRealtimeSession 双向转发直到任一端关闭，原样保留消息类型（文本/二进制）。
// 发往上游的数据帧只有客户端→上游这一个泵在写；发往客户端的数据帧由上游→客户端的泵与
// "用完断开"的 error 事件共用 clientWriteMu。收尾的 close 帧走 WriteControl（gorilla 允许并发）。
// biller 为 nil 时不做中途结算（没有用户可扣的场景），行为与以前一致。
func runGrokRealtimeSession(ctx context.Context, client, upstream *websocket.Conn, metrics *rawProtocolRelayMetrics, biller *grokRealtimeBiller, channelID int) *grokRealtimeSession {
	client.SetReadLimit(grokRealtimeReadLimit)
	s := &grokRealtimeSession{Started: time.Now()}
	var (
		clientMsgs, upstreamMsgs, responsesDone atomic.Int64
		audio                                   atomic.Bool
		// responseTerminal：会话里最近一次回复的业务终态（0 none / 1 completed / 2 unsuccessful，
		// 即 grokRealtimeResponseTerminal 的取值）。只有它能让这次会话记成成功：收过帧、正常
		// 关闭都不算，见 requestLimitSuccessTerminal。
		responseTerminal atomic.Int64
		usageMu          sync.Mutex
		firstOnce        sync.Once
		clientWriteMu    sync.Mutex
		rounds           = newRealtimeReplayRounds()
		// billKick 让结算 goroutine 立刻结一次（response.done、第一次出现音频）；容量 1、非阻塞，
		// 连着来的多次合并成一次即可，结算总是按"到此刻的累计"算。
		billKick = make(chan struct{}, 1)
	)
	kick := func() {
		select {
		case billKick <- struct{}{}:
		default:
		}
	}
	markAudio := func() {
		if !audio.Swap(true) {
			kick()
		}
	}

	type endReason struct {
		side string
		err  error
	}
	done := make(chan endReason, 2)

	// 上游 → 客户端
	go func() {
		for {
			mt, msg, err := upstream.ReadMessage()
			if err != nil {
				done <- endReason{"upstream", err}
				return
			}
			upstreamMsgs.Add(1)
			// 带 usage 的 response.done 先原样交给客户端、再结算：真要断开时，客户端先拿到这条回复，
			// 再拿到"余额用完"的 error 事件，顺序与事实一致。
			billAfterWrite, errorEvent := false, false
			firstOnce.Do(func() { metrics.SetFirstTokenTime(time.Now()) })
			if mt == websocket.BinaryMessage {
				markAudio()
			} else if mt == websocket.TextMessage {
				var ev grokRealtimeEvent
				if json.Unmarshal(msg, &ev) == nil {
					errorEvent = ev.Type == "error"
					terminal := grokRealtimeResponseTerminalOf(&ev)
					if metrics.UserID > 0 {
						if plan, detail := rounds.upstream(&ev, terminal); plan != nil {
							code, typ := upstreamErrorFields(detail)
							plan.noteEvidence(errorjudge.Evidence{Code: code, Type: typ},
								http.StatusBadRequest, channelID, metrics.RequestModel, nil, time.Time{})
						}
					}
					if grokRealtimeEventHasAudio(&ev) {
						markAudio()
					}
					// 业务终态（M1 返工）：每次回复结束/失败都记下这一次的结论，最后一次为准。
					// 计数与结算分开：ResponsesDone 是日志里的「跑完过几次」，结算只认终态。
					if terminal != grokRealtimeResponseNone {
						responseTerminal.Store(int64(terminal))
					}
					if ev.Type == "response.done" {
						responsesDone.Add(1)
						if ev.Response != nil && ev.Response.Usage != nil {
							u := ev.Response.Usage
							usageMu.Lock()
							s.UsageSeen = true
							s.Usage.InputTokens += u.InputTokens
							s.Usage.OutputTokens += u.OutputTokens
							s.Usage.TotalTokens += u.TotalTokens
							if u.InputTokenDetails.CachedTokens > 0 {
								if s.Usage.InputTokensDetails == nil {
									s.Usage.InputTokensDetails = &imagesInputTokensDetails{}
								}
								s.Usage.InputTokensDetails.CachedTokens += u.InputTokenDetails.CachedTokens
							}
							usageMu.Unlock()
							billAfterWrite = true
						}
					}
				}
			}
			if mt == websocket.TextMessage && metrics != nil && ctx.Value(upstreamIdentityContextKey{}) != true {
				msg, err = rewriteIdentityJSON(msg, passthroughIdentity{alias: metrics.RequestModel, evidence: &metrics.passthroughIdentityEvidence})
				if err != nil {
					done <- endReason{"upstream", err}
					return
				}
			}
			if errorEvent {
				scope := clientErrorScope{RequestModel: metrics.RequestModel}
				if biller != nil {
					scope.Terms = []string{biller.actualModel}
				}
				msg = safeRealtimeErrorEvent(msg, scope)
			}
			clientWriteMu.Lock()
			err = client.WriteMessage(mt, msg)
			clientWriteMu.Unlock()
			if err != nil {
				done <- endReason{"client", err}
				return
			}
			if billAfterWrite {
				kick()
			}
		}
	}()

	// 客户端 → 上游
	var sessionConfig []byte
	sessionState := map[string]any{}
	go func() {
		for {
			mt, msg, err := client.ReadMessage()
			if err != nil {
				done <- endReason{"client", err}
				return
			}
			clientMsgs.Add(1)
			if mt == websocket.BinaryMessage {
				markAudio()
				if metrics.UserID > 0 {
					rounds.sent("binary", "", nil)
				}
			} else if mt == websocket.TextMessage {
				// 会话配置跟踪（round 4）：session.update 是部分更新，深合并进累计会话状态
				// 再取白名单键规范化——后续每个业务轮的指纹都折入它，分次 update 不丢前次配置。
				var envelope struct {
					Type    string          `json:"type"`
					Session json.RawMessage `json:"session"`
				}
				if json.Unmarshal(msg, &envelope) == nil && envelope.Type == "session.update" && len(envelope.Session) > 0 {
					var update map[string]any
					if json.Unmarshal(envelope.Session, &update) == nil {
						realtimeSessionDeepMerge(sessionState, update)
						sessionConfig = realtimeSessionCanonical(sessionState)
					}
				}
				if metrics.UserID > 0 {
					eventType, eventID, plan := realtimePolicyReplayRound(msg, metrics.UserID, metrics.APIKeyID, sessionConfig)
					if status, code, message, hit := plan.replayRejection(); hit {
						payload, _ := json.Marshal(gin.H{"type": "error", "error": gin.H{
							"type": policyReplayBlockedType, "status": status, "code": code,
							"message": message, "event_id": eventID,
						}})
						clientWriteMu.Lock()
						err := client.WriteMessage(websocket.TextMessage, payload)
						clientWriteMu.Unlock()
						if err != nil {
							done <- endReason{"client", err}
							return
						}
						continue
					}
					rounds.sent(eventType, eventID, plan)
				}
				if !audio.Load() {
					var ev grokRealtimeEvent
					if json.Unmarshal(msg, &ev) == nil && grokRealtimeEventHasAudio(&ev) {
						markAudio()
					}
				}
			}
			if err := upstream.WriteMessage(mt, msg); err != nil {
				done <- endReason{"upstream", err}
				return
			}
		}
	}()

	// 中途结算：只有这一个 goroutine 调 biller.settle（会写库扣费），泵里只做非阻塞的 kick。
	cutCh := make(chan *grokRealtimeCutoff, 1)
	stopBilling := make(chan struct{})
	billingDone := make(chan struct{})
	if biller != nil {
		go func() {
			defer close(billingDone)
			timer := time.NewTimer(grokRealtimeBillingInterval)
			defer timer.Stop()
			for {
				select {
				case <-stopBilling:
					return
				case <-billKick:
				case <-timer.C:
				}
				usageMu.Lock()
				usage, usageSeen := s.Usage, s.UsageSeen
				if usage.InputTokensDetails != nil {
					d := *usage.InputTokensDetails
					usage.InputTokensDetails = &d
				}
				usageMu.Unlock()
				cut, next := biller.settle(usage, usageSeen, audio.Load(), time.Since(s.Started))
				if cut != nil {
					cutCh <- cut
					return
				}
				timer.Stop()
				select {
				case <-timer.C:
				default:
				}
				timer.Reset(next)
			}
		}()
	} else {
		close(billingDone)
	}

	var (
		first  endReason
		cutoff *grokRealtimeCutoff
	)
	select {
	case first = <-done:
	case <-ctx.Done():
		first = endReason{"server", ctx.Err()}
	case cutoff = <-cutCh:
		first = endReason{"server", cutoff}
	}

	// 上游原始关闭原因只留给审计；客户端只收到标准化原因。
	code, text := websocket.CloseNormalClosure, ""
	var ce *websocket.CloseError
	if errors.As(first.err, &ce) {
		code, text = ce.Code, ce.Text
	} else if first.err != nil {
		code, text = websocket.CloseGoingAway, "peer connection lost"
	}
	if code == websocket.CloseNoStatusReceived || code == websocket.CloseAbnormalClosure || code == websocket.CloseTLSHandshake {
		// 这几个保留码不能出现在 close 帧里。
		code = websocket.CloseGoingAway
	}
	if first.side == "upstream" {
		text = realtimeCloseReason(code)
	}
	deadline := time.Now().Add(grokRealtimeCloseGrace)
	msg := websocket.FormatCloseMessage(code, text)
	switch {
	case cutoff != nil:
		// 用完断开：先告诉客户端为什么，再 1008 关两边。
		log.Warnf("realtime session cut off by server: reason=%s %s", cutoff.Code, cutoff.Detail)
		grokRealtimeSendCutoff(client, upstream, &clientWriteMu, cutoff)
	case first.side == "upstream":
		_ = client.WriteControl(websocket.CloseMessage, msg, deadline)
	case first.side == "client":
		_ = upstream.WriteControl(websocket.CloseMessage, msg, deadline)
	default:
		_ = client.WriteControl(websocket.CloseMessage, msg, deadline)
		_ = upstream.WriteControl(websocket.CloseMessage, msg, deadline)
	}
	_ = upstream.Close()
	_ = client.Close()
	<-done // 等另一个泵退出，保证下面读到的计数是终值
	if cutoff != nil {
		<-done // 断开是服务端发起的，两个泵都还在跑，都要等
	}
	close(stopBilling)
	<-billingDone // 结算 goroutine 退出后 biller.Charged() 才是终值

	s.Duration = time.Since(s.Started)
	s.ClientMessages = clientMsgs.Load()
	s.UpstreamMsgs = upstreamMsgs.Load()
	s.ResponsesDone = responsesDone.Load()
	if terminal := responseTerminal.Load(); terminal > 0 {
		s.ResponseTerminal = grokRealtimeResponseTerminal(terminal)
	}
	s.AudioObserved = audio.Load()
	s.CloseSide = first.side
	if cutoff != nil {
		s.Cutoff = cutoff
		s.CloseCode, s.CloseText = websocket.ClosePolicyViolation, cutoff.CloseReason
	} else if ce != nil {
		s.CloseCode, s.CloseText = ce.Code, ce.Text
	} else if first.err != nil {
		s.CloseText = clientSafeMessage(first.err) // pack-1128：回下游打码
	}
	return s
}

func safeRealtimeErrorEvent(payload []byte, scope clientErrorScope) []byte {
	var event struct {
		ID    string          `json:"event_id"`
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(payload, &event)
	wire := gin.H{"type": "error", "error": safeClientFrameError(event.Error, scope)}
	if event.ID != "" {
		wire["event_id"] = event.ID
	}
	out, _ := json.Marshal(wire)
	return out
}

func realtimeCloseReason(code int) string {
	switch code {
	case websocket.CloseNormalClosure:
		return "session closed"
	case websocket.CloseGoingAway:
		return "peer connection lost"
	case websocket.ClosePolicyViolation:
		return "policy violation"
	default:
		return "connection closed"
	}
}
