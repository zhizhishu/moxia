package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

// relayLogLiveHeartbeatInterval 是实时状态流的心跳间隔：只发 SSE 注释行，防止代理超时。
const relayLogLiveHeartbeatInterval = 15 * time.Second

// relayLogLiveWriteTimeout 是单帧写入的硬上限（含 flush）。
//
// 慢消费者不许无限期占着 handler：没有写期限时，一个只会 ACK window 的 TCP 对端能让
// Write/Flush 一直阻塞，goroutine 与（更糟）借来的 gin.Context 就永远不归还。
const relayLogLiveWriteTimeout = 10 * time.Second

// LogStreamSSE 提供实时请求状态的 SSE 推送端点。
// 客户端连接后立即收到当前所有 running/finished 状态的快照，
// 然后持续接收增量更新，直到客户端断开或服务关闭。
//
// 这个 handler 是该连接**唯一**的写者：写循环就跑在 handler 自己的 goroutine 里，
// 不另起后台协程碰 c.Writer。后台协程（订阅 pump）只往通道里放帧，碰不到 Gin 上下文；
// 于是 handler 返回后不存在「还在写已归还的 Context/Writer」的窗口（B02/C09）。
func LogStreamSSE(c *gin.Context) {
	token := c.Query("token")
	tokenScope, ok := op.RelayLogStreamTokenVerify(token)
	if token == "" || !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "message": "invalid stream token"})
		return
	}
	op.RelayLogStreamTokenRevoke(token)

	// 设置 SSE 响应头
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // 禁用 nginx 缓冲

	// 订阅请求状态更新
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	frames := relay.SubscribeRequestState(ctx)
	defer relay.UnsubscribeRequestState(frames)

	// ResponseController 让我们给写操作设期限；不支持的 writer（测试记录器等）返回
	// ErrNotSupported，此时只是没有期限，写入语义不变。
	controller := http.NewResponseController(c.Writer)
	writeChunk := func(payload string) error {
		_ = controller.SetWriteDeadline(time.Now().Add(relayLogLiveWriteTimeout))
		if _, err := fmt.Fprint(c.Writer, payload); err != nil {
			return err
		}
		return controller.Flush()
	}
	writeState := func(state *relay.RequestState) error {
		data, err := json.Marshal(relay.RedactRequestState(state, tokenScope.IsAdmin))
		if err != nil {
			// 单帧序列化失败不该拖垮整条流：跳过它，后面的帧照常下发。
			return nil
		}
		return writeChunk(fmt.Sprintf("data: %s\n\n", data))
	}

	// 确保响应立即 flush（Gin 默认会缓冲）
	_ = controller.Flush()

	// 心跳 ticker：每 15 秒发送一次注释行，防止代理超时
	heartbeat := time.NewTicker(relayLogLiveHeartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ctx.Done():
			return
		case frame, open := <-frames:
			if !open {
				return
			}
			if frame.Reset {
				// 订阅端积压溢出（或首帧快照本身超限）：明确告诉客户端「增量不可信，请拉快照」。
				if err := writeChunk("event: resync\ndata: {}\n\n"); err != nil {
					return
				}
				continue
			}
			state := frame.State
			if state == nil {
				continue
			}
			// 归属隔离：管理员看全局，普通用户只看自己的行（脱敏在 RedactRequestState）。
			if !tokenScope.IsAdmin && state.UserID != tokenScope.UserID {
				continue
			}
			// 写失败说明对端已经没了，立刻收摊：继续往死连接写只会占着订阅队列，
			// 客户端重连后拿到的快照才是权威的（终态在保留期内一定补得回来）。
			if err := writeState(state); err != nil {
				return
			}
		case <-heartbeat.C:
			if err := writeChunk(": heartbeat\n\n"); err != nil {
				return
			}
		}
	}
}

// LogSnapshotJSON 提供当前所有请求状态的 JSON 快照（供轮询客户端使用）。
func LogSnapshotJSON(c *gin.Context) {
	snapshot := relay.GetRequestStateSnapshotForUser(middleware.CurrentUserID(c), middleware.CurrentUserIsAdmin(c))
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    snapshot,
	})
}
