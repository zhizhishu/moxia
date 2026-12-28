package op

import (
	"sync"

	"github.com/zhizhishu/moxia/internal/model"
)

// channelCredentialCommitMu is the shared commit boundary between publishing a
// new channel credential generation and applying balancer health side effects.
// Balancer holds it across "verify observed key is still live -> write health";
// cache publication holds it across "publish new credential identity -> retire
// old-generation health". This prevents a retired-generation check/write from
// interleaving with rotation, and removes the need for broad ResetScoped
// rollbacks.
var channelCredentialCommitMu sync.Mutex

// LockChannelCredentialCommit acquires the credential/health commit boundary and
// returns its unlock function.
func LockChannelCredentialCommit() func() {
	channelCredentialCommitMu.Lock()
	return channelCredentialCommitMu.Unlock
}

// ChannelCredentialTransitionHook is invoked while the credential commit lock is
// held after a published channel snapshot changed credential identity. The
// balancer registers a hook that retires only the retired key generations'
// health state, preserving live sibling keys.
var ChannelCredentialTransitionHook func(previous, current model.Channel)

// channelCredentialIdentityChanged reports whether a published channel snapshot
// changed credential identity (channel generation or any key identity/material).
func channelCredentialIdentityChanged(previous, current model.Channel) bool {
	if previous.ID == 0 || current.ID == 0 {
		return false
	}
	if previous.CredentialGeneration != current.CredentialGeneration {
		return true
	}
	if len(previous.Keys) != len(current.Keys) {
		return true
	}
	previousByID := make(map[int]model.ChannelKey, len(previous.Keys))
	for _, key := range previous.Keys {
		previousByID[key.ID] = key
	}
	for _, key := range current.Keys {
		old, ok := previousByID[key.ID]
		if !ok || !sameChannelKeyIdentity(old, key) {
			return true
		}
		delete(previousByID, key.ID)
	}
	return len(previousByID) != 0
}

func notifyChannelCredentialTransition(previous, current model.Channel) {
	if ChannelCredentialTransitionHook == nil || !channelCredentialIdentityChanged(previous, current) {
		return
	}
	ChannelCredentialTransitionHook(previous, current)
}

// ChannelKeyLiveIdentity returns the currently published key row for channel/key.
func ChannelKeyLiveIdentity(channelID, keyID int) (model.ChannelKey, bool) {
	if channelID <= 0 || keyID <= 0 {
		return model.ChannelKey{}, false
	}
	channel, ok := channelCache.Get(channelID)
	if !ok {
		return model.ChannelKey{}, false
	}
	for _, key := range channel.Keys {
		if key.ID == keyID {
			return key, true
		}
	}
	return model.ChannelKey{}, false
}

// channelCachePublishStageHook is a test-only barrier called at publication
// boundaries. Nil in production.
var channelCachePublishStageHook func(stage string)

func callChannelCachePublishStageHook(stage string) {
	if channelCachePublishStageHook != nil {
		channelCachePublishStageHook(stage)
	}
}

// publishChannelSetLocked replaces the full channel/key snapshots under the
// credential commit boundary and retires health state for changed identities.
// Caller holds channelCachePublishMu.
func publishChannelSetLocked(merged map[int]model.Channel, keySnapshot map[int]model.ChannelKey, previous map[int]model.Channel) {
	unlock := LockChannelCredentialCommit()
	defer unlock()
	channelCache.ReplaceAll(merged)
	callChannelCachePublishStageHook("full_channels_published_before_keys")
	channelKeyCache.ReplaceAll(keySnapshot)
	canvasChanged := len(previous) != len(merged)
	for id, previousChannel := range previous {
		currentChannel, ok := merged[id]
		if !ok {
			currentChannel = model.Channel{ID: previousChannel.ID}
		}
		canvasChanged = canvasChanged || !ok || previousChannel.Enabled != currentChannel.Enabled || previousChannel.Name != currentChannel.Name
		notifyChannelCredentialTransition(previousChannel, currentChannel)
	}
	if canvasChanged {
		signalRouteCanvasChange()
	}
}
