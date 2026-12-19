package relay

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const editFixtureURL = "https://images.invalid/fixture?sig=not-a-token"
const editNB3 = "gemini-nano-banana-3"

func editFixturePNG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func editFixtureData(m string, b []byte) string {
	return "data:" + m + ";base64," + base64.StdEncoding.EncodeToString(b)
}

func TestGeminiEditSourceOrderAndSharedLimit(t *testing.T) {
	a, b, c := []byte("first-inline"), editFixturePNG(t, 1, 1, color.White), []byte("last-inline")
	payload := map[string]any{"image": editFixtureData("image/png", a), "images": []any{map[string]any{"image_url": map[string]any{"url": editFixtureURL}}, editFixtureData("image/png", c)}}
	calls := 0
	fetch := func(ctx context.Context, url string, left int) (fetchedImageBytes, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || url != editFixtureURL || left != len(b) {
			t.Fatalf("wrong deadline, URL or remaining budget: %d", left)
		}
		return fetchedImageBytes{Raw: b, MimeType: "image/png"}, nil
	}
	parts, err := geminiEditSourceParts(context.Background(), payload, "ordinary", fetch, len(a)+len(b)+len(c))
	if err != nil || len(parts) != 3 || calls != 1 {
		t.Fatalf("parts %d, calls %d: %v", len(parts), calls, err)
	}
	for i, original := range [][]byte{a, b, c} {
		got, err := base64.StdEncoding.DecodeString(parts[i].InlineData.Data)
		if err != nil || sha256.Sum256(got) != sha256.Sum256(original) {
			t.Fatalf("source %d changed", i+1)
		}
	}
	// At the real 32 MiB boundary, a remotely sourced mask shares the bytes
	// left by an inline base. The fake downloader never allocates the excess.
	full := make([]byte, maxDownloadedImageBytes-1)
	payload = map[string]any{"image": editFixtureData("image/png", full), "mask": editFixtureURL}
	calls = 0
	_, err = geminiEditSourceParts(context.Background(), payload, editNB3, func(_ context.Context, _ string, left int) (fetchedImageBytes, error) {
		calls++
		if left != 1 {
			t.Fatalf("remaining=%d", left)
		}
		return fetchedImageBytes{}, errImageDownloadTooLarge
	}, maxDownloadedImageBytes)
	var safe geminiInputError
	if !errors.As(err, &safe) || calls != 1 || !strings.Contains(safe.Error(), "32 MiB") {
		t.Fatalf("limit/calls=%d: %v", calls, err)
	}
}

func TestGeminiEditRejectsBeforeDownload(t *testing.T) {
	url := editFixtureURL
	for _, tc := range []struct {
		name string
		p    map[string]any
	}{
		{editNB3, map[string]any{"image": url, "images": []any{map[string]any{"file_id": "unknown"}}}},
		{editNB3, map[string]any{"image": []any{url}}},
		{editNB3, map[string]any{"image": url, "mask": []any{url}}},
		{editNB3, map[string]any{"image": url, "images": url, "mask": url}},
		{"ordinary", map[string]any{"image": url, "mask": url}},
		{editNB3, map[string]any{"images": make([]any, 15)}},
		{"ordinary", map[string]any{"images": make([]any, 17)}},
		{editNB3, map[string]any{"image": url, "mask": map[string]any{"image_url": map[string]any{"file_id": "unknown", "url": url}}}},
		{"ordinary", map[string]any{"image": url, "images": []any{nil}}},
	} {
		_, err := geminiEditSourceParts(context.Background(), tc.p, tc.name, func(context.Context, string, int) (fetchedImageBytes, error) {
			t.Fatal("preflight attempted download")
			return fetchedImageBytes{}, nil
		}, maxDownloadedImageBytes)
		var safe geminiInputError
		if !errors.As(err, &safe) {
			t.Fatalf("expected safe error: %v", err)
		}
	}
}

func editFixtureRotatedJPEG(t *testing.T, orientation byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 3, 2)), nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, orientation, 0, 0, 0, 0, 0, 0, 0}
	raw := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, byte(len(exif) + 2)}, exif...)
	return append(raw, buf.Bytes()[2:]...)
}

func editWireOpaqueAlphaPNG() []byte {
	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(tag string, b []byte) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(b)))
		out.Write(n[:])
		out.WriteString(tag)
		out.Write(b)
		sum := crc32.NewIEEE()
		sum.Write([]byte(tag))
		sum.Write(b)
		binary.BigEndian.PutUint32(n[:], sum.Sum32())
		out.Write(n[:])
	}
	chunk("IHDR", []byte{0, 0, 0, 2, 0, 0, 0, 3, 8, 4, 0, 0, 0})
	var idat bytes.Buffer
	zw := zlib.NewWriter(&idat)
	for y := 0; y < 3; y++ {
		zw.Write([]byte{0, 255, 255, 255, 255})
	}
	zw.Close()
	chunk("IDAT", idat.Bytes())
	chunk("IEND", nil)
	return out.Bytes()
}

func TestGeminiEditRemoteMaskAndDisplayedDimensions(t *testing.T) {
	base := editFixtureRotatedJPEG(t, 6)
	for _, tc := range []struct {
		label string
		mask  []byte
		ok    bool
	}{
		{"display dimensions", editFixturePNG(t, 2, 3, color.White), true},
		{"sensor dimensions", editFixturePNG(t, 3, 2, color.White), false},
		{"black", editFixturePNG(t, 2, 3, color.Black), false},
		{"gray", editFixturePNG(t, 2, 3, color.Gray{Y: 128}), false},
		{"transparent", editFixturePNG(t, 2, 3, color.Transparent), false},
		{"opaque declared alpha", editWireOpaqueAlphaPNG(), false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			p := map[string]any{"image": editFixtureData("image/jpeg", base), "mask": editFixtureURL}
			parts, err := geminiEditSourceParts(context.Background(), p, editNB3, func(context.Context, string, int) (fetchedImageBytes, error) {
				return fetchedImageBytes{Raw: tc.mask, MimeType: "image/png"}, nil
			}, maxDownloadedImageBytes)
			if tc.ok {
				if err != nil || len(parts) != 2 || parts[0].ImageMetadata.ReferenceType != "BASE_IMAGE" || parts[1].ImageMetadata.ReferenceType != "MASK" {
					t.Fatalf("hard mask roles: %v", err)
				}
			} else {
				var safe geminiInputError
				if !errors.As(err, &safe) {
					t.Fatalf("expected safe rejection: %v", err)
				}
			}
		})
	}
	if err := validateRemoteGeminiMask(editFixtureRotatedJPEG(t, 9), editFixturePNG(t, 3, 2, color.White)); err == nil {
		t.Fatal("invalid orientation accepted")
	}
}

func TestGeminiEditPreparationSafeErrorAndCancellation(t *testing.T) {
	fetch := func(context.Context, string, int) (fetchedImageBytes, error) {
		return fetchedImageBytes{}, errors.New("blocked fixture URL " + editFixtureURL)
	}
	p := map[string]any{"image": editFixtureURL}
	_, err := geminiEditSourceParts(context.Background(), p, "ordinary", fetch, maxDownloadedImageBytes)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	finishGeminiEditPreparation(context.Background(), c, err)
	if w.Code != 400 || strings.Contains(w.Body.String(), "sig=") || strings.Contains(w.Body.String(), "images.invalid") {
		t.Fatalf("unredacted error: %d", w.Code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	if !errors.Is(finishGeminiEditPreparation(ctx, c, err), context.Canceled) || c.Writer.Written() {
		t.Fatal("cancellation wrote an error")
	}
	logCopy := geminiSafeEditLogPayload(p)
	if _, ok := logCopy["image"]; ok || p["image"] != editFixtureURL {
		t.Fatal("unsafe log or changed wire payload")
	}
}

func TestGeminiEditHandlerRejectsWithoutUpstreamAndLeavesNativeReferences(t *testing.T) {
	dbctx := setupRelayErrorDB(t)
	var calls atomic.Int32
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"b64_json":"YQ=="}]}`))
	}))
	defer up.Close()
	for i, typ := range []outbound.OutboundType{outbound.OutboundTypeGemini, outbound.OutboundTypeOpenAIChat} {
		model := []string{"edit-gemini-shape-fixture", "edit-native-shape-fixture"}[i]
		createImageBridgeGroup(t, dbctx, up.URL, model, "fixture-model", typ)
		group, err := op.GroupGetEnabledMap(model, dbctx)
		if err != nil || len(group.Items) == 0 {
			t.Fatalf("missing fixture group: %v", err)
		}
		keyState := func() [2]int64 {
			ch, err := op.ChannelGet(group.Items[0].ChannelID, dbctx)
			if err != nil {
				t.Fatal(err)
			}
			keys := ch.GetAvailableChannelKeys()
			if len(keys) != 1 {
				t.Fatalf("fixture keys: %d", len(keys))
			}
			return [2]int64{int64(keys[0].StatusCode), keys[0].LastUseTimeStamp}
		}
		before := keyState()
		src := []any{map[string]any{"file_id": "fixture"}, map[string]any{"image_url": editFixtureURL}}
		body, _ := json.Marshal(map[string]any{"model": model, "prompt": "edit", "images": src})
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		ImagesHandler("/images/edits", c)
		if i == 0 {
			if w.Code != 400 || calls.Load() != 0 || keyState() != before || strings.Contains(w.Body.String(), "sig=") {
				t.Fatalf("Gemini status=%d calls=%d", w.Code, calls.Load())
			}
		} else {
			expected, _ := json.Marshal(src)
			forwarded, _ := json.Marshal(got["images"])
			if w.Code != 200 || calls.Load() != 1 || !bytes.Equal(expected, forwarded) {
				t.Fatalf("native status=%d calls=%d", w.Code, calls.Load())
			}
		}
	}
}

func TestGeminiEditPreparationReusedByModelClass(t *testing.T) {
	ctx := context.Background()
	var prep geminiEditPreparation
	p := map[string]any{"prompt": "edit", "image": editFixtureData("image/png", editFixturePNG(t, 1, 1, color.White))}
	a, err := prep.forModel(ctx, false, nil, "", p, "ordinary")
	if err != nil {
		t.Fatal(err)
	}
	b, err := prep.forModel(ctx, false, nil, "", p, "another-ordinary")
	if err != nil || a.parts[0] != b.parts[0] {
		t.Fatal("same class did not reuse prepared inputs")
	}
	c, err := prep.forModel(ctx, false, nil, "", p, editNB3)
	if err != nil || c.parts[0] != b.parts[0] || len(prep.byNB3) != 2 {
		t.Fatal("different class did not revalidate the same source")
	}
}
