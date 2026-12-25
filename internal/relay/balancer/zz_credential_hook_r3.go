package balancer

import "github.com/zhizhishu/moxia/internal/op"

// Credential retirement is performed atomically with cache publication by
// retireChannelCredentialHealth (registered as ChannelCredentialTransitionHook).
// The legacy post-publish ResetScoped ran after new-generation traffic could
// already have installed legitimate protection and would clear it blindly, so
// the rotated hook is intentionally a no-op. This file sorts after
// credential_hook.go so its init assignment wins deterministically.
func init() {
	op.ChannelCredentialRotatedHook = func(channelID int, keyIDs []int) {}
}
