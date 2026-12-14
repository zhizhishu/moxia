package balancer

import (
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

func (it *Iterator) SkipWithStatus(id int, name string, status model.AttemptStatus, reason string, remaining time.Duration) {
	it.Skip(id, 0, name, reason)
	attempt := &it.attempts[len(it.attempts)-1]
	attempt.Status, attempt.RetryAfter = status, remaining
}
