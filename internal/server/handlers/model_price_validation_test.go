package handlers

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 本文件：模型价格写入的严格校验 —— 4 个 token 单价（input/output/cache_read/cache_write）+
// 每次调用单价（per_call），负数、NaN、±Inf 一律 400，且一个字节都不落库。
//
// JSON 本身写不出 NaN/Inf（encoding/json 拒绝非有限数字），所以非有限值由 validateLLMPrice 的
// 直接单测覆盖；HTTP 侧逐字段覆盖负数与合法值（0 与正数照收）。

// llmPriceWith 只把 field 这一个单价设成 value，其余字段留非零值：确保报错来自目标字段。
func llmPriceWith(field string, value float64) model.LLMPrice {
	price := model.LLMPrice{Input: 1, Output: 1, CacheRead: 1, CacheWrite: 1, PerCall: 1}
	switch field {
	case "input":
		price.Input = value
	case "output":
		price.Output = value
	case "cache_read":
		price.CacheRead = value
	case "cache_write":
		price.CacheWrite = value
	case "per_call":
		price.PerCall = value
	default:
		panic("unknown price field " + field)
	}
	return price
}

func TestValidateLLMPriceRejectsNegativeNaNInf(t *testing.T) {
	fields := []string{"input", "output", "cache_read", "cache_write", "per_call"}
	bad := []struct {
		name  string
		value float64
	}{
		{"negative", -0.5},
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	}
	for _, field := range fields {
		for _, tc := range bad {
			err := validateLLMPrice(llmPriceWith(field, tc.value))
			if err == nil {
				t.Fatalf("%s=%v (%s): expected an error", field, tc.value, tc.name)
			}
			if !strings.Contains(err.Error(), field) {
				t.Fatalf("%s=%v (%s): error must name the offending field, got %q", field, tc.value, tc.name, err.Error())
			}
		}
		// 0 与正数照旧合法（0 = 不启用按次计费 / token 价跟随库）。
		for _, good := range []float64{0, 0.25, 1234.5} {
			if err := validateLLMPrice(llmPriceWith(field, good)); err != nil {
				t.Fatalf("%s=%v must be accepted: %v", field, good, err)
			}
		}
	}
	// 全零价格行是正常的占位行，不是错误。
	if err := validateLLMPrice(model.LLMPrice{}); err != nil {
		t.Fatalf("all-zero price must be accepted: %v", err)
	}
}

func TestUpdateLLMRejectsInvalidPriceForEveryField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupModelGetDB(t)
	stored := model.LLMPrice{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 0.7, PerCall: 0.25}
	if err := op.LLMCreate(model.LLMInfo{Name: "price-guard", LLMPrice: stored}, ctx); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, field := range []string{"input", "output", "cache_read", "cache_write", "per_call"} {
		w := postUpdateLLM(t, `{"name":"price-guard","`+field+`":-0.5}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s<0 must be rejected with 400, got %d body=%s", field, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "价格字段 "+field) {
			t.Fatalf("%s<0: the explanation must name the field, got %s", field, w.Body.String())
		}
		if row := loadLLMRow(t, "price-guard"); row.LLMPrice != stored {
			t.Fatalf("%s<0 must not be written, row = %+v want %+v", field, row.LLMPrice, stored)
		}
	}
}

func TestUpdateLLMAcceptsZeroAndPositivePrices(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupModelGetDB(t)
	if err := op.LLMCreate(model.LLMInfo{Name: "price-ok"}, ctx); err != nil {
		t.Fatalf("create: %v", err)
	}
	// 全 0：合法的占位（token 价跟随库、不启用按次计费）。
	if w := postUpdateLLM(t, `{"name":"price-ok","input":0,"output":0,"cache_read":0,"cache_write":0,"per_call":0}`); w.Code != http.StatusOK {
		t.Fatalf("zero prices: status %d body=%s", w.Code, w.Body.String())
	}
	if row := loadLLMRow(t, "price-ok"); !row.LLMPrice.IsZero() {
		t.Fatalf("zero prices must be stored as-is, got %+v", row.LLMPrice)
	}
	// 正数：原样落库。
	if w := postUpdateLLM(t, `{"name":"price-ok","input":1.5,"output":2.5,"cache_read":0.25,"cache_write":0.75,"per_call":3}`); w.Code != http.StatusOK {
		t.Fatalf("positive prices: status %d body=%s", w.Code, w.Body.String())
	}
	want := model.LLMPrice{Input: 1.5, Output: 2.5, CacheRead: 0.25, CacheWrite: 0.75, PerCall: 3}
	if row := loadLLMRow(t, "price-ok"); row.LLMPrice != want {
		t.Fatalf("stored price = %+v want %+v", row.LLMPrice, want)
	}
}

func TestCreateLLMRejectsNegativePrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupModelGetDB(t)
	for _, field := range []string{"input", "output", "cache_read", "cache_write", "per_call"} {
		name := "created-bad-" + field
		w := postCreateLLM(t, `{"name":"`+name+`","`+field+`":-1}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("create with %s<0 must be 400, got %d body=%s", field, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "价格字段 "+field) {
			t.Fatalf("create %s<0: the explanation must name the field, got %s", field, w.Body.String())
		}
		var count int64
		if err := db.GetDB().Model(&model.LLMInfo{}).Where("name = ?", name).Count(&count).Error; err != nil {
			t.Fatalf("count price rows of %s: %v", name, err)
		}
		if count != 0 {
			t.Fatalf("a rejected create must not leave a price row for %s", name)
		}
	}
	// 合法建档照旧成功：0 与正数都收。
	if w := postCreateLLM(t, `{"name":"created-ok","input":1.5,"per_call":0}`); w.Code != http.StatusOK {
		t.Fatalf("valid create: status %d body=%s", w.Code, w.Body.String())
	}
	if row := loadLLMRow(t, "created-ok"); row.LLMPrice.Input != 1.5 || row.PerCall != 0 {
		t.Fatalf("valid create stored %+v", row.LLMPrice)
	}
}

func postCreateLLM(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/model/create", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	createLLM(c)
	return w
}
