package relay

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

type preparedGeminiEdit struct {
	payload map[string]any
	parts   []*transformerModel.GeminiPart
	spec    any
	method  string
}

// Only this request owns the cache. A new candidate may have different mask rules.
type geminiEditPreparation struct {
	byNB3     map[bool]*preparedGeminiEdit
	nativeLog bool
}

func (p *geminiEditPreparation) forModel(ctx context.Context, multi bool, bc *bodycache.BodyCache, boundary string, payload map[string]any, name string) (*preparedGeminiEdit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nb3 := transformerModel.IsNanoBanana3(name)
	base := p.byNB3[nb3]
	if base == nil {
		if other := p.byNB3[!nb3]; other != nil {
			if err := checkGeminiEditClass(other.parts, nb3); err != nil {
				return nil, err
			}
			base = other
		} else {
			var err error
			base, err = directOrPreparedGeminiEdit(ctx, nil, multi, bc, boundary, payload, name)
			if err != nil {
				return nil, err
			}
		}
		if p.byNB3 == nil {
			p.byNB3 = make(map[bool]*preparedGeminiEdit, 2)
		}
		p.byNB3[nb3] = base
	}
	result := *base
	wire := strings.TrimSpace(name)
	if wire == "" {
		wire = strings.TrimSpace(stringFromPayload(result.payload, "model"))
	}
	spec, method, err := geminiImageRequestSpec(wire, result.payload, strings.TrimSpace(stringFromPayload(result.payload, "prompt")), result.parts)
	var invalid geminiInputError
	if errors.As(err, &invalid) {
		return nil, geminiInputError("invalid Gemini image edit parameters; check the prompt, size and options")
	}
	result.spec, result.method = spec, method // Other errors remain channel-specific and retain their existing handling.
	return &result, nil
}

func finishGeminiEditPreparation(ctx context.Context, c *gin.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var safe geminiInputError
	if !errors.As(err, &safe) {
		err = geminiInputError("invalid image edit inputs; check the image, mask and size")
	}
	geminiImageBadRequest(c, err)
	return err
}

func geminiSafeEditLogPayload(payload map[string]any) map[string]any {
	safe := maps.Clone(payload)
	delete(safe, "image")
	delete(safe, "images")
	delete(safe, "mask")
	return safe
}

func (p *geminiEditPreparation) selectEditLog(metrics *imagesRelayMetrics, native bool, payload map[string]any) {
	if native == p.nativeLog {
		return
	}
	p.nativeLog = native
	if !native {
		payload = geminiSafeEditLogPayload(payload)
	}
	p.initLog(metrics, "", false, false, nil, payload)
}

func closeImagesBodyCache(bc *bodycache.BodyCache) {
	if err := bc.Close(); err != nil {
		log.Warnf("failed to close images body cache: %v", err)
	}
}

func geminiImageRequestBodyAndURLWithInput(baseURL, modelName, key string, payload map[string]any, prompt string, parts []*transformerModel.GeminiPart, prepared ...*preparedGeminiEdit) ([]byte, string, error) {
	var spec any
	var method string
	if len(prepared) > 0 && prepared[0] != nil {
		spec, method = prepared[0].spec, prepared[0].method
	}
	if spec == nil {
		var err error
		spec, method, err = geminiImageRequestSpec(modelName, payload, prompt, parts)
		if err != nil {
			return nil, "", err
		}
	}
	body, err := json.Marshal(spec)
	if err != nil {
		return nil, "", err
	}
	u, err := joinGeminiModelMethod(baseURL, modelName, method, key)
	return body, u, err
}

func writeFinalImagesError(c *gin.Context, stream, gateExhausted bool, finalErr error, attemptSecrets []string, writeJSONErr func(*gin.Context, int, string, string)) {
	// Once SSE headers are committed, write an in-band failure instead of JSON.
	if stream && c.Writer.Written() {
		writeImagesStreamFailure(c, finalErr)
		return
	}
	status, code, message := relayErrorResponse(finalErr, attemptSecrets...)
	if gateExhausted {
		// 头部未提交时才写得出节奏提示；Retry-After 口径与 relay.go 相同（固定 1s）。
		status, code, message = http.StatusTooManyRequests, channelRateLimitedCode, channelRateLimitedMessage
		c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	}
	writeJSONErr(c, status, code, message)
}

func (p *geminiEditPreparation) initLog(metrics *imagesRelayMetrics, endpoint string, stream, multi bool, bc *bodycache.BodyCache, payload map[string]any) {
	if endpoint == "/images/edits" && !stream && !multi {
		payload = geminiSafeEditLogPayload(payload)
	}
	metrics.RequestContent = metrics.upstreamBodyLog.contentWithImages(func(capture *imageCapture) string {
		return buildImagesRequestContentForLogWith(multi, bc, payload, capture)
	})
}
