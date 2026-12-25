package relay

type RawProtocolOptions struct {
	Endpoint        string
	Name            string
	DefaultModel    string
	BinaryResponse  bool
	NonBilling      bool
	ResponseLogNote string
	// OmitAbsentModel：客户端 JSON 正文里**没有** model 字段时，上游正文也不补。
	//
	// 为什么需要：xAI 语音 REST（POST /v1/tts）的正文是 {text, voice_id, language…}，
	// 协议里根本没有 model（模型由端点本身决定）。raw 默认会把路由用的模型名写进
	// 正文，对这类上游就是往请求里凭空塞一个它不认识的字段。客户端自己带了 model
	// 时仍照旧改写（model_mapping 照常生效）。零值 = 改动前行为，存量端点字节不变。
	OmitAbsentModel bool
	// RejectStream：客户端 stream=true 时直接 400（OpenAI Decisions API 不支持流式）。
	RejectStream bool
	// PerCallBilling：成功但响应里没有任何 token 用量时，按模型价格行的 per_call
	// 计一次费（与 /v1/videos、异步图片同一口径）。零值 = 改动前行为。
	PerCallBilling bool
	// Set from the original form: absent model parts are never added on the wire.
	hasMultipartModel bool
}
