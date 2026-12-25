package batchimage

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// vertexCombinedReader 把多个 GCS 对象首尾相接读成一个流。
//
// 为什么需要它：上层只有"打开结果、逐行解析"这一个动作。让上层去处理多分片
// 会把 provider 的细节漏上去。
type vertexCombinedReader struct {
	ctx      context.Context
	provider *vertexProvider
	client   *http.Client
	settings vertexSettings
	token    string
	objects  []string

	index   int
	current io.ReadCloser
}

// Read 实现 io.Reader，跨对象边界连续读。
func (r *vertexCombinedReader) Read(p []byte) (int, error) {
	for {
		if r.current == nil {
			if r.index >= len(r.objects) {
				return 0, io.EOF
			}
			next, err := r.openObject(r.objects[r.index])
			if err != nil {
				return 0, err
			}
			r.current = next
			r.index++
		}
		n, err := r.current.Read(p)
		if err == io.EOF {
			// 当前对象读完，关掉它再继续下一个。
			r.current.Close()
			r.current = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

// Close 实现 io.Closer。
func (r *vertexCombinedReader) Close() error {
	if r.current != nil {
		err := r.current.Close()
		r.current = nil
		return err
	}
	return nil
}

// openObject 打开一个 GCS 对象（media 下载）。
//
// 【不认票】这一跳属于 OpenResult 已经认下的那一张票（换 token、列前缀、逐分片下载
// 全是一次结果读取的内部跳数）。在这里再 AdmitOperation 会让一次多分片读取吃掉好几
// 份并发位与 RPM 名额，并发位=1 的渠道上还会被自己前一张票挡住。
func (r *vertexCombinedReader) openObject(object string) (io.ReadCloser, error) {
	endpoint := gcsBaseURL(r.settings.baseURL) + "/storage/v1/b/" + url.PathEscape(r.settings.bucket) +
		"/o/" + url.PathEscape(object) + "?alt=media"
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("batch image: build gcs download request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("User-Agent", batchImageUserAgent)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("batch image: download gcs object: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, newUpstreamError("download gcs object", resp.StatusCode, body)
	}
	return resp.Body, nil
}
