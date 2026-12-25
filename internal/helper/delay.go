package helper

import (
	"context"
	"net/http"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func GetUrlDelay(httpClient *http.Client, url string, ctx context.Context) (int, error) {
	if err := xurl.ValidateAdminOutboundURL(url); err != nil {
		return 0, err
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", model.DefaultGenericUA)
	if err := validateDelayDestination(req); err != nil {
		return 0, err
	}
	client, err := guardedDelayClient(httpClient)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return int(time.Since(start).Milliseconds()), nil
}
