package channel

import (
	"context"

	"github.com/zhizhishu/moxia/internal/op"
)

func RecentAttempts(ctx context.Context, opts op.ChannelAttemptsOptions) (op.ChannelAttemptsResult, error) {
	return op.ChannelRecentAttempts(ctx, opts)
}
