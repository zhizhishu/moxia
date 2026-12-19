package relay

import (
	"net/http"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const responsesHostedImageUnsupportedReason = "channel type does not support Responses hosted image_generation tool"

// Keep channel names out of the public error, but distinguish a route configuration
// failure from a transient upstream outage. The standard local-route projection
// returns this code and retains the per-channel reasons only in the audit log.
var errResponsesHostedImageRoute = &localRelayError{
	status: http.StatusServiceUnavailable, code: "moxia_responses_hosted_image_unsupported",
	message:  "no available channel: " + responsesHostedImageUnsupportedReason,
	strategy: "local_route_selection;reason=responses_hosted_image_unsupported;upstream_forwarded=false",
}

func (h *relayHandlerPhases) classifyHostedImageExhaustion(hostedImage bool) {
	if !hostedImage || (h.lastErr != nil && h.lastErr != errResponsesHostedImageRoute) {
		return
	}
	// A fallback sweep may add a different skip or gate refusal. Don't let the
	// earlier all-incompatible sweep mask its normal terminal error.
	h.lastErr = nil
	current := h.iter.Attempts()
	if len(current) == 0 || h.gateSkippedCount != 0 {
		return
	}
	for _, sweep := range [][]dbmodel.ChannelAttempt{h.allAttempts, current} {
		for _, attempt := range sweep {
			if attempt.Status != dbmodel.AttemptSkipped || attempt.Msg != responsesHostedImageUnsupportedReason {
				return
			}
		}
	}
	h.lastErr = errResponsesHostedImageRoute
}

func isResponsesHostedImageToolRequest(req *transformerModel.InternalLLMRequest) bool {
	return req != nil && req.RawAPIFormat == transformerModel.APIFormatOpenAIResponse &&
		!req.IsDirectImageModelRequest() && req.HasImageGenerationTool()
}

func isResponsesHostedImageCompatibleChannelType(channelType outbound.OutboundType) bool {
	return channelType == outbound.OutboundTypeOpenAIResponse
}

func isResponsesHostedImageCandidateCompatible(channel *dbmodel.Channel, item dbmodel.GroupItem) bool {
	if channel != nil && isResponsesHostedImageCompatibleChannelType(channel.Type) {
		return true
	}
	wireModel := wireModelForItem(channel, item)
	return (&transformerModel.InternalLLMRequest{Model: wireModel}).IsDirectImageModelRequest()
}

// A previous attempt may have replaced Model with its channel-specific wire name.
// Always classify the client's model, including on a fallback or rescue sweep.
func (h *relayHandlerPhases) requestedResponsesHostedImage() bool {
	return isResponsesHostedImageToolRequest(&transformerModel.InternalLLMRequest{
		Model: h.requestModel, RawAPIFormat: h.internalRequest.RawAPIFormat, Tools: h.internalRequest.Tools,
	})
}
