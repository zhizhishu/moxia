package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	adminchannel "github.com/zhizhishu/moxia/internal/admin/channel"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

const channelAttemptsMaxHours = int(op.ChannelAttemptsMaxWindow / time.Hour)

// listChannelAttempts returns recent persisted business attempts for one real
// channel, optionally narrowed by real channel_key_id and model. It is mounted
// under the existing admin-only /api/v1/channel group.
func listChannelAttempts(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	channelID, err := strconv.Atoi(strings.TrimSpace(c.Query("channel_id")))
	if err != nil || channelID <= 0 {
		resp.Error(c, http.StatusBadRequest, "channel_id must be a positive integer")
		return
	}
	opts := op.ChannelAttemptsOptions{ChannelID: channelID}
	if raw := strings.TrimSpace(c.Query("channel_key_id")); raw != "" {
		keyID, err := strconv.Atoi(raw)
		if err != nil || keyID <= 0 {
			resp.Error(c, http.StatusBadRequest, "channel_key_id must be a positive integer")
			return
		}
		opts.ChannelKeyID = keyID
	}
	opts.Model = strings.TrimSpace(c.Query("model"))

	q := c.Request.URL.Query()
	if q.Has("start_time") || q.Has("end_time") {
		start, end, err := parseLogTimeRange(c)
		if q.Has("hours") || err != nil || start == nil || end == nil || *start <= 0 || *end < *start || int64(*end)-int64(*start) > int64(op.ChannelAttemptsMaxWindow/time.Second) {
			resp.Error(c, http.StatusBadRequest, "provide a positive start_time and end_time within 30 days, without hours")
			return
		}
		opts.StartTime, opts.EndTime = int64(*start), int64(*end)
	} else {
		hours := op.ChannelAttemptsDefaultHours
		if q.Has("hours") {
			hours, err = strconv.Atoi(q.Get("hours"))
			if err != nil || hours < 1 || hours > channelAttemptsMaxHours {
				resp.Error(c, http.StatusBadRequest, "hours must be between 1 and 720")
				return
			}
		}
		opts.EndTime = time.Now().Unix()
		opts.StartTime = opts.EndTime - int64(hours)*3600
	}

	if q.Has("limit") {
		limit, err := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
		if err != nil || limit < 1 {
			resp.Error(c, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		opts.Limit = limit
	}
	if opts.Limit > op.ChannelAttemptsMaxLimit {
		opts.Limit = op.ChannelAttemptsMaxLimit
	}

	result, err := adminchannel.RecentAttempts(c.Request.Context(), opts)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "channel attempts unavailable")
		return
	}
	resp.Success(c, result)
}
