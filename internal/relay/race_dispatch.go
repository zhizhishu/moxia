package relay

import (
	"fmt"
	"net/http"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/model"
)

// runChannelRace executes concurrent/hedged requests across up to N available keys of a
// single channel. Original interface preserved: it races only the first clamped batch of
// keys and returns the untouched remainder for the caller to try next.
func runChannelRace(
	parentReq *relayRequest,
	channel *dbmodel.Channel,
	keys []dbmodel.ChannelKey,
	outAdapter model.Outbound,
	requestEndpoint string,
	capabilityKey string,
	firstTokenTimeoutSec int,
) (attemptResult, []dbmodel.ChannelKey) {
	concurrency := clampRaceConcurrency(channel.RaceKeyConcurrency)
	if concurrency > len(keys) {
		concurrency = len(keys)
	}
	racerKeys := keys[:concurrency]
	remainingKeys := keys[concurrency:]

	delay := raceDelay(channel)
	template := parentReq.internalRequest
	runtimeModel := runtimeModelForChannel(channel, template)

	contenders := make([]raceContender, 0, len(racerKeys))
	for i, key := range racerKeys {
		contenders = append(contenders, raceContender{
			channel:         channel,
			key:             key,
			internalRequest: template,
			delay:           time.Duration(i) * delay,
			runtimeModel:    runtimeModel,
			capabilityKey:   capabilityKey,
		})
	}

	result, _ := runRaceContenders(parentReq, contenders, requestEndpoint, firstTokenTimeoutSec)
	return result, remainingKeys
}

// nextRaceWave peels the next wave (≤ raceWaveGlobalCap) off an interleaved contender
// queue, honouring each channel's configured per-channel cap (clampRaceConcurrency).
// Because the queue is round-robin interleaved, taking the prefix yields one key per
// channel first, then fills the remaining global slots. The untouched tail is returned
// for the next wave — this is a pure splitter, not a scheduler.
func nextRaceWave(queue []raceContender) (wave []raceContender, rest []raceContender) {
	perChannel := make(map[int]int)
	for _, c := range queue {
		if c.channel == nil {
			continue
		}
		if len(wave) >= raceWaveGlobalCap {
			rest = append(rest, c)
			continue
		}
		if perChannel[c.channel.ID] >= clampRaceConcurrency(c.channel.RaceKeyConcurrency) {
			rest = append(rest, c)
			continue
		}
		wave = append(wave, c)
		perChannel[c.channel.ID]++
	}
	return wave, rest
}

// applyWaveDelays (re)computes each contender's hedge delay for the wave it is about to
// run: the j-th contender of a channel in this wave starts after j*RaceDelayMs.
func applyWaveDelays(wave []raceContender) {
	seen := make(map[int]int)
	for i := range wave {
		if wave[i].channel == nil {
			continue
		}
		chID := wave[i].channel.ID
		wave[i].delay = time.Duration(seen[chID]) * raceDelay(wave[i].channel)
		seen[chID]++
	}
}

// runGroupRace runs waves of contenders in sequence, aggregating failures, until success,
// a committed (Written) response, a fatal client rejection, or exhaustion. On total
// failure it returns the real last error with the maximum observed Retry-After.
func runGroupRace(
	parentReq *relayRequest,
	contenders []raceContender,
	endpoint string,
	firstTokenTimeout int,
) (attemptResult, *raceWinner) {
	queue := contenders
	var last attemptResult
	var maxRetryAfter time.Duration
	ranAny := false

	for len(queue) > 0 {
		// Never launch another wave once the caller's context is gone: the client
		// disconnected (or the request was canceled), so a fresh upstream request would be
		// pure waste. Stop before spending the next wave.
		if raceParentContextDone(parentReq) {
			if !ranAny {
				return attemptResult{Success: false, Err: raceParentContextErr(parentReq), StatusCode: http.StatusBadGateway}, nil
			}
			break
		}
		wave, rest := nextRaceWave(queue)
		if len(wave) == 0 {
			break
		}
		applyWaveDelays(wave)

		result, winner := runRaceContenders(parentReq, wave, endpoint, firstTokenTimeout)
		ranAny = true
		if result.RetryAfter > maxRetryAfter {
			maxRetryAfter = result.RetryAfter
		}
		if result.Success || result.Written || result.Fatal {
			return result, winner
		}
		last = result
		queue = rest
	}

	if !ranAny {
		return attemptResult{Success: false, Err: fmt.Errorf("no race contenders"), StatusCode: http.StatusBadGateway}, nil
	}
	last.RetryAfter = maxRetryAfter
	return last, nil
}

// raceParentContextDone reports whether the caller's HTTP request context is already
// gone (client disconnect / cancellation). Nil-safe for tests.
func raceParentContextDone(req *relayRequest) bool {
	return raceParentContextErr(req) != nil
}

// raceParentContextErr returns the caller request context's error (nil when alive).
func raceParentContextErr(req *relayRequest) error {
	if req == nil || req.c == nil || req.c.Request == nil {
		return nil
	}
	return req.c.Request.Context().Err()
}
