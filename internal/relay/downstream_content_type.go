package relay

import (
	"mime"
	"strings"
)

func safeDownstreamContentType(raw string) string {
	media, params, err := mime.ParseMediaType(raw)
	if err != nil {
		return "application/octet-stream"
	}
	switch {
	case media == "application/json", media == "text/event-stream", media == "text/plain",
		media == "application/x-ndjson", media == "application/octet-stream":
	case strings.HasSuffix(media, "+json"), strings.HasPrefix(media, "application/vnd."), strings.HasPrefix(media, "application/x-amz-json-"):
		media = "application/json"
	case strings.HasPrefix(media, "image/"), strings.HasPrefix(media, "audio/"), strings.HasPrefix(media, "video/"):
	case strings.HasPrefix(media, "text/"):
		media = "text/plain"
	default:
		media = "application/octet-stream"
	}
	if charset := params["charset"]; charset != "" {
		return mime.FormatMediaType(media, map[string]string{"charset": charset})
	}
	return media
}
