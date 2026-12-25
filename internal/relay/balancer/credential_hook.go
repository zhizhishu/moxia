package balancer

import "github.com/zhizhishu/moxia/internal/op"

func init() {
	op.ChannelCredentialRotatedHook = func(channelID int, keyIDs []int) {
		for _, keyID := range keyIDs {
			ResetScoped(channelID, keyID, "")
		}
	}
}
