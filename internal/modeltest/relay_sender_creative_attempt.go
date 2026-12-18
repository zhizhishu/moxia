package modeltest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/relay"
	tm "github.com/zhizhishu/moxia/internal/transformer/model"
	"net/http"
)

// Run on a dedicated sender allocated by the worker, never mutate a shared
// channel or shared transport. Ordinary Send/Ask call sites remain unchanged.
func (s *RelaySender) AskCreative(ctx context.Context, ask modelverify.Ask, model string, pin relay.CreativeRoute, permit func(context.Context) (bool, error)) (modelverify.Response, relay.CreativeFacts, error) {
	if s == nil || s.creativeEffort == "" {
		return modelverify.Response{}, relay.CreativeFacts{}, errors.New("creative sender not configured")
	}
	ctx, scope := relay.NewCreativeAttempt(ctx, pin, permit)
	selected, err := scope.ChannelView(s.channel, model)
	if err != nil {
		return modelverify.Response{}, scope.Facts(), err
	}
	single, err := NewRelaySender(selected, s.requestModel, s.endpoint)
	if err != nil {
		return modelverify.Response{}, scope.Facts(), err
	}
	single.SetCreativeThinkingEffort(s.creativeEffort)
	resp, err := single.Ask(ctx, ask)
	s.lastCreativeEffective.Store(single.LastCreativeEffectiveEffort())
	return resp, scope.Facts(), err
}

func creativeSendFailure(status int, parsed *tm.InternalLLMResponse, body []byte) (int, *tm.InternalLLMResponse, error) {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if status == http.StatusTooManyRequests && json.Unmarshal(body, &envelope) == nil && envelope.Error.Code == "channel_rate_limited" {
		return status, parsed, ErrChannelGateBusy
	}
	// The raw relay error can include a provider body or URL. Never copy it
	// into Creative item storage, even if a partial response is available.
	return status, parsed, fmt.Errorf("转发未完成（HTTP %d）；用量以实际上报为准", status)
}

// Fail closed if authorization, endpoint, proxy or gate configuration changed
// since the worker's snapshot. Key health/cost counters naturally evolve;
// this deliberately errs on the side of NOT dispatching a stale snapshot.
func CreativeChannelSnapshot(ch dbmodel.Channel) ([32]byte, error) {
	ch.Stats = nil
	ch.Protection = nil
	raw, err := json.Marshal(ch)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(raw), nil
}
