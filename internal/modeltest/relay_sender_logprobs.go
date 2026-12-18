package modeltest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// DriftLogprobsProtocolSupported describes this relay path, not model capability.
// Responses does not round-trip top-k output through the response adapter.
func DriftLogprobsProtocolSupported(channelType outbound.OutboundType, endpoint string) bool {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = defaultProbeEndpoint
	}
	in, err := relayInboundFor(endpoint)
	return err == nil && chatTopKPath(channelType, in)
}

func chatTopKPath(out outbound.OutboundType, in inbound.InboundType) bool {
	return in == inbound.InboundTypeOpenAIChat &&
		(out == outbound.OutboundTypeOpenAIChat || out == outbound.OutboundTypeCustomOpenAIChat)
}

// A fixed-temperature drift item (with or without top-k) must not silently turn
// into two samples if a thinking parameter is refused.
func singleSamplingCall(ask modelverify.Ask) bool {
	return ask.WantTopLogprobs != 0 || (ask.Temperature != nil && *ask.Temperature == 0)
}

// Operate on the protocol's existing body at its original serialization point.
// No second request, extra sender, header changes or alternate transport.
func (s *RelaySender) marshalProbeSampling(body map[string]any, ask modelverify.Ask) ([]byte, error) {
	k := ask.WantTopLogprobs
	if k < 0 || k > 5 {
		return nil, fmt.Errorf("top-k must be between 0 and 5")
	}
	if ask.Temperature != nil {
		if s.inboundType == inbound.InboundTypeGemini {
			config, _ := body["generationConfig"].(map[string]any)
			if config == nil {
				config = map[string]any{}
				body["generationConfig"] = config
			}
			config["temperature"] = *ask.Temperature
		} else {
			body["temperature"] = *ask.Temperature
		}
	}
	if s.inboundType == inbound.InboundTypeAnthropic && singleSamplingCall(ask) && ask.MaxTokens != nil && *ask.MaxTokens > 0 {
		body["max_tokens"] = *ask.MaxTokens
	}
	if k > 0 && chatTopKPath(s.channel.Type, s.inboundType) {
		body["logprobs"], body["top_logprobs"] = true, k
	}
	return json.Marshal(body)
}

func (s *RelaySender) samplingResponse(ask modelverify.Ask, parsed *transformermodel.InternalLLMResponse, err error) modelverify.Response {
	result := ProbeResponseFrom(parsed)
	if ask.WantTopLogprobs == 0 {
		return result
	}
	switch {
	case ask.WantTopLogprobs < 0 || ask.WantTopLogprobs > 5:
		result.LogprobsStatus = "invalid"
	case !chatTopKPath(s.channel.Type, s.inboundType):
		result.LogprobsStatus = "unsupported_protocol"
	case rejectsTopLogprobs(err):
		result.LogprobsStatus = "unsupported_upstream"
	case err != nil || parsed == nil || len(parsed.Choices) == 0 || parsed.Choices[0].Logprobs == nil:
		result.LogprobsStatus = "not_returned"
	default:
		// Match ProbeResponseFrom: only the first choice owns the graded answer.
		result.TopLogprobs, result.LogprobsStatus = copyTopLogprobs(parsed.Choices[0].Logprobs.Content, ask.WantTopLogprobs)
	}
	return result
}

func rejectsTopLogprobs(err error) bool {
	var status *modelverify.UpstreamStatusError
	if !errors.As(err, &status) || (status.Status != 400 && status.Status != 422) || status.Err == nil {
		return false
	}
	msg := strings.ToLower(status.Err.Error())
	if !strings.Contains(msg, "logprobs") {
		return false
	}
	for _, clue := range []string{"unsupported", "not supported", "does not support", "unknown parameter", "unrecognized", "not permitted", "not allowed"} {
		if strings.Contains(msg, clue) {
			return true
		}
	}
	return false
}

func usableLogprob(token string, lp float64) bool {
	// The relay's normalized structs use float64, so absent/null collapses to
	// zero, indistinguishable from an explicitly reported log(1). Do not treat
	// this ambiguous value as certainty. -9999 is a protocol sentinel.
	return token != "" && lp < 0 && lp > -9999 && !math.IsNaN(lp) && !math.IsInf(lp, 0)
}

func copyTopLogprobs(tokens []transformermodel.TokenLogprob, k int) ([]modelverify.TokenLogprob, string) {
	if len(tokens) == 0 {
		return nil, "not_returned"
	}
	var missing bool
	out := make([]modelverify.TokenLogprob, 0, len(tokens))
	for _, tok := range tokens {
		if len(tok.TopLogprobs) == 0 {
			missing = true
			continue
		}
		if len(tok.TopLogprobs) > k || !usableLogprob(tok.Token, tok.Logprob) {
			return nil, "invalid"
		}
		t := modelverify.TokenLogprob{Token: tok.Token, Logprob: tok.Logprob}
		seen := make(map[string]bool, len(tok.TopLogprobs))
		var mass float64
		for _, a := range tok.TopLogprobs {
			if !usableLogprob(a.Token, a.Logprob) || seen[a.Token] {
				return nil, "invalid"
			}
			seen[a.Token] = true
			mass += math.Exp(a.Logprob)
			t.Top = append(t.Top, modelverify.TopLogprobAlt{Token: a.Token, Logprob: a.Logprob})
		}
		if mass > 1+1e-6 {
			return nil, "invalid"
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, "not_returned"
	}
	if missing {
		return nil, "invalid"
	}
	return out, "captured"
}
