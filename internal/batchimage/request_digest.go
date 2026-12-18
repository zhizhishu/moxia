package batchimage

import (
	"encoding/json"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"strings"
)

// batchImagePolicyDigest uses the same complete content at admission and at
// dispatch, without model/provider/metadata or the generated batch handle.
func batchImagePolicyDigest(items []SubmitItem, responseMimeType, aspectRatio, imageSize string, task ...string) ([32]byte, bool) {
	type reference struct {
		MIMEType string `json:"mime_type"`
		DataHash string `json:"data_hash"`
		FileURI  string `json:"file_uri"`
	}
	content := make([]map[string]any, 0, len(items))
	for _, item := range items {
		refs := make([]reference, 0, len(item.ReferenceImages))
		for _, image := range item.ReferenceImages {
			refs = append(refs, reference{image.MimeType, op.BatchImageRequestHash(image.Data), image.FileURI})
		}
		content = append(content, map[string]any{
			"custom_id": strings.TrimSpace(item.CustomID),
			"prompt":    item.Prompt,
			"count":     item.OutputCount,
			"refs":      refs,
		})
	}
	body := map[string]any{
		"batch_image_items":  content,
		"response_mime_type": responseMimeType,
		"aspect_ratio":       aspectRatio,
		"image_size":         imageSize,
	}
	if len(task) > 0 && task[0] != "" {
		body["task"] = task[0]
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return [32]byte{}, false
	}
	return requestaudit.PolicyReplayDigest("application/json", payload)
}
