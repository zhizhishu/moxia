package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/batchimage"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
)

func TestPolicyReplayBatchSubmissionStopsBeforeJobCreation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupGeminiModelsDB(t)
	const userID = 23
	const digestBody = `{"batch_image_items":[{"custom_id":"garden","prompt":"a postcard","count":0,"refs":[]}],"response_mime_type":"","aspect_ratio":"","image_size":""}`
	digest, ok := requestaudit.PolicyReplayDigest("application/json", []byte(digestBody))
	if !ok {
		t.Fatal("fixture must produce a digest")
	}
	if _, created := requestaudit.PolicyReplay.Mark(userID, digest, "content_policy", 1, http.StatusForbidden); !created {
		t.Fatal("fixture must create a replay block")
	}
	old := batchImageService
	batchImageService = &batchimage.Service{Settings: func(context.Context) batchimage.Settings { return batchimage.Settings{Enabled: true} }}
	t.Cleanup(func() { batchImageService = old })

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Set("user_id", userID)
	c.Set("api_key_id", 2)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/images/batches", strings.NewReader(`{"model":"different-route","items":[{"custom_id":"garden","prompt":"a postcard"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	HandleBatchImageSubmit(c)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), `"code":"content_policy"`) {
		t.Fatalf("batch replay: status=%d body=%s, want local 403 with the policy code", recorder.Code, recorder.Body.String())
	}
	var jobs int64
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).Count(&jobs).Error; err != nil || jobs != 0 {
		t.Fatalf("batch replay created %d jobs (count error: %v)", jobs, err)
	}
}
