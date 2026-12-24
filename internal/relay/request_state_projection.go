package relay

// 实时页终态错误的投影入口（从 request_state.go 拆出，保持单文件 ≤500 行）。
//
// 与对外错误共用同一份投影：普通用户只看统一公开值（上游类失败 → 503 /
// service_unavailable），管理员看真实上游状态/错误码；上游原文只在 Error 串里，
// 而 Error 对普通用户已经被 publicRequestState 白名单挡住。

// markFailedProjected 用与对外错误同一份投影填写终态。
func (s *RequestState) markFailedProjected(err error) {
	s.markFailedProjectedAs(err, 0, "")
}

// markFailedProjectedAs 是 markFailedProjected 的可覆盖版本：收尾路径已经算过**真正
// 下发给客户端的**那一份投影（例如渠道限流闸门是 429 而不是统一 503），优先采用它，
// 保证实时页与 wire 上的状态/码完全同口径。
func (s *RequestState) markFailedProjectedAs(err error, publicStatus int, publicCode string, secrets ...string) {
	if err == nil {
		if publicStatus <= 0 {
			s.markFailed("")
			return
		}
		// 没有错误对象，但收尾已经把**真正下发的**公开投影算出来了（整轮被渠道闸门拒 = 429、
		// 管理员取消 = 503）：实时终态只能读同一份投影，不能退化成无投影的通用失败（B10）。
		s.markFailedWithProjection("", 0, "", publicStatus, publicCode)
		return
	}
	rawStatus, rawCode, _, _ := relayErrorDetails(err)
	if publicStatus <= 0 {
		publicStatus, _, publicCode, _ = classifyClientError(err, clientErrorScope{})
	}
	s.markFailedWithProjection(loggedFailureMessage(err, secrets), rawStatus, rawCode, publicStatus, publicCode)
}

// markFailedWithProjection 是终态写入的唯一实现（markFailed 的零值投影也走它）。
//
// 投影按「非空即定稿」写入：一旦收到过明确的公开投影（例如 wire 上真正下发的
// 429 channel_rate_limited），后续没有新投影的收尾不得把它抹成 0/""。普通用户的
// 终态行只剩统一错误码这一条线索，清掉它等于把「被限流」显示成「未知失败」（C07）。
func (s *RequestState) markFailedWithProjection(err string, rawStatus int, rawCode string, publicStatus int, publicCode string) {
	stateMu.Lock()
	defer stateMu.Unlock()

	if s.Status != "running" {
		return
	}
	// 先写错误投影再走统一终态出口：完成/过期时刻、发布与保留环口径和其他终态一致。
	if rawStatus != 0 || rawCode != "" {
		s.rawErrorStatus, s.rawErrorCode = rawStatus, rawCode
	}
	if publicStatus != 0 || publicCode != "" {
		s.ErrorStatus, s.ErrorCode = publicStatus, publicCode
	}
	s.markTerminalLocked("failed", err)
}
