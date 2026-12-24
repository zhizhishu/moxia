package relay

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	resp "github.com/zhizhishu/moxia/internal/httperror"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// Without a wire model field the provider runs the endpoint default, not a
// mapped candidate name. Never authorize one model while sending the other.
func (o RawProtocolOptions) dispatchModel(mapped string, multipart bool, payload map[string]any) string {
	_, present := payload["model"]
	if (multipart && !o.hasMultipartModel) || (!multipart && o.OmitAbsentModel && !present) {
		return o.DefaultModel
	}
	return mapped
}

type standaloneAttemptKey struct{}

type standaloneAttempt struct {
	scope    *op.RescueDispatchScope
	key      model.ChannelKey
	fallback bool
}

func standaloneAttemptContext(ctx context.Context, c *gin.Context, scope *op.RescueDispatchScope, key model.ChannelKey, planGroup, returned, retry bool) context.Context {
	a := standaloneAttempt{key: key}
	// APIKeyAuth marks every public request. Even a first serial dispatch can
	// have waited in policy audit or request preparation while authority changed.
	if scope != nil && (scope.KeyID != 0 || c.GetString("request_type") != "" || retry || returned) {
		a.scope = scope
		a.fallback = !scope.Explicit && !planGroup && (returned || (!scope.PlanRoute && scope.RuleID != 0))
	}
	return context.WithValue(ctx, standaloneAttemptKey{}, a)
}

// Only public Images/Raw selection installs this value. Embedded bridges and
// pinned channel tests retain their own admission and accounting. Check after
// preparing the real request, before consuming the gate ticket or recording
// traffic. A refusal also unblocks a streaming multipart body writer.
func beginStandaloneSend(req *http.Request, channelID int, wire string, ticket *balancer.GateAdmission) (func(), error) {
	a, bound := req.Context().Value(standaloneAttemptKey{}).(standaloneAttempt)
	if bound && a.scope != nil {
		if err := a.scope.CheckPreparedDispatch(req.Context(), channelID, wire, a.fallback, a.key); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return nil, errRescuePlanRevoked
		}
	}
	sealGateAdmissionBeforeSend(ticket, req)
	if bound && req.Context().Err() == nil {
		return balancer.BeginRuntimeAttempt(channelID, a.key.ID, wire), nil
	}
	return func() {}, nil
}

// Carry the same ID into the Images log (which otherwise allocates at insert).
// This error is created after the dispatch decision, never used to select a key.
type standaloneDenial struct{ logID int64 }

func (e standaloneDenial) Error() string { return errRescuePlanRevoked.Error() }
func (e standaloneDenial) Unwrap() error { return errRescuePlanRevoked }

func standaloneDenialLogID(err error) int64 {
	var denial standaloneDenial
	if errors.As(err, &denial) {
		return denial.logID
	}
	return 0
}

func writeStandaloneDenial(c *gin.Context, requestModel string) error {
	denial := standaloneDenial{logID: ensureRelayRequestLogID(c)}
	id := formatRelayRequestID(denial.logID)
	status, typ, code, msg := publicFailureProjection(id)
	if !c.Writer.Written() {
		writePublicRequestIDHeader(c, id)
		resp.OpenAIError(c, status, typ, code, msg)
	} else if isResponsesInboundPath(c.Request.URL.Path) {
		writeResponsesFailedSSE(c, requestModel, code, msg)
	} else {
		writeChatErrorSSE(c, code, msg, typ)
	}
	return denial
}
