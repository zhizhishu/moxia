package relay

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/logimage"
)

type imagesRequestState struct {
	*RequestState
	success bool
	lastErr error
	// Immutable credentials for the last attempted upstream, never serialized.
	failureSecrets []string
}

func startImagesRequestState(c *gin.Context, model, endpoint string, userID, apiKeyID int, cancel context.CancelFunc) *imagesRequestState {
	names := requestOwnerNames{
		User: c.GetString("user_name"), APIKey: c.GetString("api_key_name"), UserAgent: c.Request.UserAgent(),
	}
	return &imagesRequestState{RequestState: newRequestStateWithNames(model, endpoint, userID, apiKeyID, names, cancel)}
}

// 先判终态，再由调用方释放 cancel；已标 blocked 的请求不会被覆盖。
func (s *imagesRequestState) finish(ctx context.Context) {
	switch {
	case s.success:
		s.markSuccess()
	case ctx.Err() != nil:
		s.markCanceled()
	case s.lastErr != nil:
		s.markFailed(loggedFailureMessage(s.lastErr, s.failureSecrets))
	default:
		s.markFailed("request ended without a successful upstream response")
	}
}

const (
	imagesResponseLogKey = "moxia.images.response-log"
	imagesResponseMax    = 32 << 20
)

// Gemini 桥直接向下游编码 JSON，不经过 proxyNonStream。只在这一路补一个有界镜像。
func mirrorGeminiImageResponse(c *gin.Context, usage **imagesUsage, attemptErr *error) func() {
	if _, enabled := c.Get(imagesResponseLogKey); !enabled {
		return func() {}
	}
	mirror := newImagesJSONDeliveryRecorder(c.Writer)
	mirror.json.limit = imagesResponseMax
	c.Writer = mirror
	return func() {
		c.Writer = mirror.ResponseWriter
		if *attemptErr == nil && identityJSONContentType(c.Writer.Header().Get("Content-Type")) {
			captureImagesResponse(c, mirror.json.buf, *usage)
		}
	}
}

// 只读已交付的 JSON，不动下游内容或按张计费的交付证据。日志缺省沿用 usage 摘要。
func captureImagesResponse(c *gin.Context, body []byte, usage *imagesUsage) {
	value, _ := c.Get(imagesResponseLogKey)
	m, _ := value.(*imagesRelayMetrics)
	if m == nil || len(body) == 0 || len(body) > imagesResponseMax {
		return
	}
	var response struct {
		Error json.RawMessage `json:"error"`
		Data  []struct {
			Base64 string `json:"b64_json"`
			URL    string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &response) != nil || (len(response.Error) > 0 && string(response.Error) != "null") {
		return
	}
	m.ResponseContent = m.upstreamBodyLog.contentWithImagesField("response_content", func(capture *imageCapture) string {
		var images []string
		count := 0
		for _, item := range response.Data {
			before := len(images)
			if u := strings.TrimSpace(item.URL); imageTaskValidHTTPURL(u) {
				images = append(images, u)
			}
			if capture != nil && item.Base64 != "" {
				if capture.archive != nil {
					placeholder, reason := capture.archive.captureBase64Payload(item.Base64, "image", "unknown", 0)
					if placeholder != "" {
						images = append(images, placeholder)
					} else if reason != "" {
						images = append(images, "[image omitted: "+reason+"]")
					}
				} else if raw := imageTaskCompactBase64(item.Base64); raw != "" {
					if decodedBase64SizeStr(raw) > logimage.MaxImageBytes {
						images = append(images, "[image omitted: "+omitReasonTooLarge+"]")
					} else if data, err := decodeLogBase64(raw); err == nil && len(data) > 0 {
						placeholder, reason := capture.register(data, -1)
						if placeholder != "" {
							images = append(images, placeholder)
						} else if reason != "" {
							images = append(images, "[image omitted: "+reason+"]")
						}
					}
				}
			}
			if len(images) > before {
				count++
			}
		}
		if count == 0 {
			return ""
		}
		m.ImageCount = count
		b, _ := json.Marshal(struct {
			Usage  *imagesUsage `json:"usage,omitempty"`
			Images []string     `json:"images"`
		}{usage, images})
		return string(b)
	})
}
