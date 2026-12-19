package relay

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	inopenai "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	outopenai "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const hostedAccountingMain = "fixture-hosted-main"

func TestHostedImageResponsesAccountingContract(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	rates := dbmodel.LLMPrice{Input: 2, Output: 7, ImageOutputPrice: 28, TextOutputPrice: 3}
	if err := op.LLMCreate(dbmodel.LLMInfo{Name: hostedAccountingMain, LLMPrice: rates, Source: dbmodel.LLMSourceManual}, ctx); err != nil {
		t.Fatal(err)
	}
	const item = `{"id":"ig_contract","type":"image_generation_call","status":"completed","result":"aW1n","vendor_usage":{"image_tokens":99999}}`
	for _, tc := range []struct {
		name       string
		details    string
		imgTokens  int64
		textTokens int64
		outputCost float64 // per million, before the plan multiplier
	}{
		{"subset", `,"output_tokens_details":{"image_tokens":72,"text_tokens":28}`, 72, 28, 72*28 + 28*3},
		{"capped_at_parent", `,"output_tokens_details":{"image_tokens":170,"text_tokens":6}`, 170, 6, 100 * 28},
		{"item_is_not_usage", "", 0, 0, 100 * 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := hostedAccountingBody(item, tc.details)
			out := &outopenai.ResponseOutbound{}
			resp, err := out.TransformResponse(ctx, &http.Response{
				StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
			})
			if err != nil {
				t.Fatal(err)
			}
			checkHostedImageBill(t, resp, tc.imgTokens, tc.textTokens, tc.outputCost)
		})
	}

	t.Run("replayed_stream", func(t *testing.T) {
		body := hostedAccountingBody(item, `,"output_tokens_details":{"image_tokens":72,"text_tokens":28}`)
		done := `{"type":"response.output_item.done","output_index":0,"item":` + item + `}`
		end := `{"type":"response.completed","response":` + body + `}`
		out, in := &outopenai.ResponseOutbound{}, &inopenai.ResponseInbound{}
		for _, event := range []string{
			`{"type":"response.image_generation_call.partial_image","output_index":0,"item_id":"ig_contract","partial_image_index":0,"partial_image_b64":"YQ=="}`,
			`{"type":"response.image_generation_call.partial_image","output_index":0,"item_id":"ig_contract","partial_image_index":1,"partial_image_b64":"Yg=="}`,
			done, done, end, end,
		} {
			chunk, err := out.TransformStream(ctx, []byte(event))
			if err != nil {
				t.Fatal(err)
			}
			if chunk == nil {
				continue // replayed output_item.done
			}
			if event != end && chunk.Usage != nil {
				t.Fatal("preview or item produced independent usage")
			}
			if _, err := in.TransformStream(ctx, chunk); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := in.GetInternalResponse(ctx)
		if err != nil || resp == nil {
			t.Fatalf("aggregate stream: %v", err)
		}
		finalImages := 0
		for _, c := range resp.Choices {
			if c.Message != nil {
				for _, p := range c.Message.Content.MultipleContent {
					if p.ImageURL != nil {
						finalImages++
					}
				}
			}
		}
		if finalImages != 1 {
			t.Fatalf("unique final images = %d; want one", finalImages)
		}
		checkHostedImageBill(t, resp, 72, 28, 72*28+28*3)
	})
}

func hostedAccountingBody(item, details string) string {
	return fmt.Sprintf(`{"id":"resp_contract","object":"response","model":%q,"status":"completed","output":[%s],"usage":{"input_tokens":8,"output_tokens":100,"total_tokens":108%s}}`, hostedAccountingMain, item, details)
}

func checkHostedImageBill(t *testing.T, resp *tmodel.InternalLLMResponse, image, text int64, rawOutput float64) {
	t.Helper()
	if resp == nil || resp.Usage == nil || resp.Usage.CompletionTokens != 100 {
		t.Fatal("lost authoritative parent output")
	}
	if split := chatImageModalities(resp.Usage); split.outputImage != image || split.outputText != text {
		t.Fatalf("captured image/text = %d/%d; want %d/%d", split.outputImage, split.outputText, image, text)
	}
	metrics := &RelayMetrics{RequestModel: hostedAccountingMain}
	metrics.SetAccessPlan(&dbmodel.AccessPlan{BillingProfile: &dbmodel.AccessBillingProfile{
		DefaultMultiplier: 2,
		ModelRules:        []dbmodel.AccessBillingModelRule{{ModelName: hostedAccountingMain, Enabled: true, Multiplier: 3}},
	}}, nil, true)
	metrics.SetInternalResponse(resp, hostedAccountingMain)
	wantIn, wantOut := float64(8*2*6)*1e-6, rawOutput*6e-6
	if metrics.Stats.InputToken != 8 || metrics.Stats.OutputToken != 100 ||
		metrics.BillingSnapshot.FinalMultiplier != 6 || metrics.BillingSnapshot.BillingModelName != hostedAccountingMain ||
		math.Abs(metrics.Stats.InputCost-wantIn) > 1e-12 || math.Abs(metrics.Stats.OutputCost-wantOut) > 1e-12 ||
		math.Abs(metrics.BillingSnapshot.FinalOutputCost-wantOut) > 1e-12 {
		t.Fatalf("billed %+v (snapshot %+v); want input=%g output=%g", metrics.Stats, metrics.BillingSnapshot, wantIn, wantOut)
	}
}
