package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"

	tm "github.com/zhizhishu/moxia/internal/transformer/model"
)

// The generator authors IFD fields from their semantic values. Tests label
// the geometry from the chosen orientation, never by walking encoded offsets.
type geometryIFDEntry struct {
	tag, typ uint16
	count    uint32
	value    uint16
}

func geometryIFD(order binary.ByteOrder, entries ...geometryIFDEntry) []byte {
	var out bytes.Buffer
	out.WriteString("Exif\x00\x00")
	if order == binary.LittleEndian {
		out.WriteString("II")
	} else {
		out.WriteString("MM")
	}
	put := func(v any) {
		if err := binary.Write(&out, order, v); err != nil {
			panic(err)
		}
	}
	put(uint16(42))
	put(uint32(8))
	put(uint16(len(entries)))
	for _, e := range entries {
		put(e.tag)
		put(e.typ)
		put(e.count)
		put(e.value)
		put(uint16(0))
	}
	put(uint32(0))
	return out.Bytes()
}

func geometryJPEG(t *testing.T, w, h int, segments ...[]byte) []byte {
	t.Helper()
	var jpg, out bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	out.Write(jpg.Bytes()[:2])
	for _, seg := range segments {
		out.Write([]byte{0xff, 0xe1})
		if err := binary.Write(&out, binary.BigEndian, uint16(2+len(seg))); err != nil {
			t.Fatal(err)
		}
		out.Write(seg)
	}
	out.Write(jpg.Bytes()[2:])
	return out.Bytes()
}

func TestGeminiDisplayGeometryProperty(t *testing.T) {
	const seed = 505051
	r := rand.New(rand.NewSource(seed))
	var seen [2][8]int
	var flaws [10]int
	for i := 0; i < 1024; i++ {
		w, h := 3+r.Intn(19), 1+r.Intn(11)
		if w == h {
			w++
		}
		endian, rotation, shape := (i/8)%2, i%8+1, (i/16)%10
		order := []binary.ByteOrder{binary.LittleEndian, binary.BigEndian}[endian]
		e := geometryIFDEntry{0x0112, 3, 1, uint16(rotation)}
		segment := geometryIFD(order, e)
		segments := [][]byte{segment}
		wx, hx, ok := w, h, true
		if rotation >= 5 {
			wx, hx = h, w
		}
		switch shape {
		case 0: // one valid orientation
			seen[endian][rotation-1]++
		case 1: // no EXIF
			segments, wx, hx = nil, w, h
		case 2: // unrelated tag
			e.tag = 0x0131
			segments, wx, hx = [][]byte{geometryIFD(order, e)}, w, h
		case 3: // identical metadata in separate APP1 segments
			segments = append(segments, segment)
		case 4:
			e.value = uint16(rotation%8 + 1)
			segments, ok = append(segments, geometryIFD(order, e)), false
		case 5:
			segments, ok = [][]byte{geometryIFD(order, e, e)}, false
		case 6:
			e.typ = 4
			segments, ok = [][]byte{geometryIFD(order, e)}, false
		case 7:
			e.count = 2
			segments, ok = [][]byte{geometryIFD(order, e)}, false
		case 8:
			e.value = 9
			segments, ok = [][]byte{geometryIFD(order, e)}, false
		case 9:
			segments, ok = [][]byte{segment[:len(segment)-1]}, false
		}
		x, y, valid := geminiDisplaySize(geometryJPEG(t, w, h, segments...))
		if valid != ok || (valid && (x != wx || y != hx)) {
			t.Fatalf("seed=%d sample=%d order=%d rotation=%d shape=%d raw=%dx%d got=%dx%d/%t want=%dx%d/%t",
				seed, i, endian, rotation, shape, w, h, x, y, valid, wx, hx, ok)
		}
		flaws[shape]++
	}
	for order, directions := range seen {
		for d, n := range directions {
			if n == 0 {
				t.Fatalf("no valid endian=%d orientation=%d", order, d+1)
			}
		}
	}
	for k, n := range flaws {
		if n == 0 {
			t.Fatalf("missing shape %d", k)
		}
	}
	measure := func(v uint16) (int, int) {
		x, y, ok := geminiDisplaySize(geometryJPEG(t, 13, 3, geometryIFD(binary.BigEndian, geometryIFDEntry{0x0112, 3, 1, v})))
		if !ok {
			t.Fatal("valid metadata rejected")
		}
		return x, y
	}
	x4, y4 := measure(4)
	x5, y5 := measure(5)
	if x4 == x5 || x4 != y5 || y4 != x5 {
		t.Fatal("orientation 4 -> 5 did not transpose")
	}
}

// Force a truecolor+alpha declaration even though every sample is opaque.
// The encoded IHDR is checked separately from the pixels.
type geometryDeclaredAlpha struct{ *image.NRGBA }

func (geometryDeclaredAlpha) Opaque() bool { return false }

type geometryPNGPool struct{ b *png.EncoderBuffer }

func (p *geometryPNGPool) Get() *png.EncoderBuffer  { return p.b }
func (p *geometryPNGPool) Put(b *png.EncoderBuffer) { p.b = b }

func TestGeminiMaskGeometryProperty(t *testing.T) {
	const seed = 505052
	r := rand.New(rand.NewSource(seed))
	var pool geometryPNGPool
	encoder := png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &pool}
	var classSeen [9]int
	var remotePass, inlineOnly, rotatedRemoteOnly int
	for i := 0; i < 1200; i++ {
		w, h := 2+r.Intn(9), 2+r.Intn(9)
		if w == h {
			w++
		}
		switch i % 13 {
		case 0:
			w, h = 16, 2
		case 1:
			w, h = 2, 17
		}
		orientation := uint16(1 + (i/9)%8)
		raw := geometryJPEG(t, w, h, geometryIFD(binary.LittleEndian, geometryIFDEntry{0x0112, 3, 1, orientation}))
		dw, dh := w, h
		if orientation >= 5 {
			dw, dh = h, w
		}
		mw, mh := w, h
		switch (i / 11) % 3 {
		case 1:
			mw, mh = dw, dh
		case 2:
			mw++
		}
		rect := image.Rect(0, 0, mw, mh)
		k := i % len(classSeen)
		classSeen[k]++
		mono := image.NewGray(rect)
		mono.SetGray(0, 0, color.Gray{Y: 255})
		var img image.Image = mono
		hardPixels, inlinePixels := true, true
		switch k {
		case 0: // gray: black and white
		case 1: // entirely black
			mono.SetGray(0, 0, color.Gray{})
			hardPixels = false
		case 2: // middle gray
			mono.SetGray(1, 1, color.Gray{Y: 93})
			hardPixels, inlinePixels = false, false
		case 3, 4, 5, 6:
			rgba := image.NewNRGBA(rect)
			for j := 3; j < len(rgba.Pix); j += 4 {
				rgba.Pix[j] = 255
			}
			rgba.SetNRGBA(0, 0, color.NRGBA{255, 255, 255, 255})
			img = rgba
			switch k {
			case 3: // fully opaque RGB, no alpha declaration
			case 4:
				img, hardPixels = geometryDeclaredAlpha{rgba}, false
			case 5: // binary alpha plus non-monochrome opaque color is legal inline
				rgba.SetNRGBA(0, 0, color.NRGBA{0, 30, 50, 0})
				rgba.SetNRGBA(1, 1, color.NRGBA{72, 99, 8, 255})
				hardPixels = false
			case 6:
				rgba.SetNRGBA(1, 1, color.NRGBA{255, 255, 255, 127})
				hardPixels, inlinePixels = false, false
			}
		case 7, 8:
			palette := color.Palette{color.Black, color.White}
			if k == 8 {
				palette = append(palette, color.Transparent) // never referenced
				hardPixels = false
			}
			pal := image.NewPaletted(rect, palette)
			pal.SetColorIndex(0, 0, 1)
			img = pal
		}
		var out bytes.Buffer
		if err := encoder.Encode(&out, img); err != nil {
			t.Fatal(err)
		}
		mask := out.Bytes()
		if k == 4 && mask[25] != 6 {
			t.Fatal("fixture lost its explicit alpha declaration")
		}
		if k == 8 && (mask[25] != 3 || !bytes.Contains(mask, []byte("tRNS"))) {
			t.Fatal("fixture lost indexed transparency")
		}
		// Reject or accept by semantic labels chosen before encoding.
		wantRemote := mw == dw && mh == dh && dw <= 8*dh && dh <= 8*dw && hardPixels
		wantInline := mw == w && mh == h && inlinePixels
		originalBase, originalMask := bytes.Clone(raw), bytes.Clone(mask)
		errRemote := validateRemoteGeminiMask(raw, mask)
		a := geminiEditBlob("image/jpeg", base64.StdEncoding.EncodeToString(raw))
		b := geminiEditBlob("image/png", base64.StdEncoding.EncodeToString(mask))
		parts, errInline := geminiReferenceParts([]*tm.GeminiPart{a}, b, editNB3)
		if (errRemote == nil) != wantRemote || (errInline == nil) != wantInline {
			t.Fatalf("seed=%d sample=%d class=%d raw=%dx%d orient=%d mask=%dx%d hard=%v/%t inline=%v/%t",
				seed, i, k, w, h, orientation, mw, mh, errRemote, wantRemote, errInline, wantInline)
		}
		if !bytes.Equal(raw, originalBase) || !bytes.Equal(mask, originalMask) {
			t.Fatal("source bytes changed")
		}
		if wantInline {
			geometryCheckParts(t, parts, originalBase, originalMask)
		}
		if wantRemote {
			remotePass++
		}
		if wantInline && !wantRemote {
			inlineOnly++
		}
		if wantRemote && !wantInline {
			rotatedRemoteOnly++
		}
	}
	for k, n := range classSeen {
		if n == 0 {
			t.Fatalf("class %d absent", k)
		}
	}
	if remotePass == 0 || inlineOnly == 0 || rotatedRemoteOnly == 0 {
		t.Fatal("mask contracts not distinguished")
	}
	for _, tc := range []struct {
		w, h int
		ok   bool
	}{
		{2048, 256, true}, {256, 2048, true}, {2049, 257, false}, {257, 2049, false},
		{2048, 255, false}, {255, 2048, false}, {0, 1, false}, {1, 0, false},
	} {
		if geminiMaskSizeOK(tc.w, tc.h) != tc.ok {
			t.Fatalf("size boundary %dx%d", tc.w, tc.h)
		}
	}
	// Actual images on both sides of the cap; use shallow rectangles so
	// full pixel validation has bounded memory even under -race.
	for _, n := range []int{2048, 2049} {
		h := (n + 7) / 8
		base := geometryJPEG(t, n, h)
		mask := editFixturePNG(t, n, h, color.White)
		b := geminiEditBlob("image/jpeg", base64.StdEncoding.EncodeToString(base))
		m := geminiEditBlob("image/png", base64.StdEncoding.EncodeToString(mask))
		want := n == 2048
		if (validateRemoteGeminiMask(base, mask) == nil) != want || (validateGeminiBinaryMask(b, m) == nil) != want {
			t.Fatalf("full-image cap mismatch at %dx%d", n, h)
		}
	}
	// Exercise role assignment for the remote-mask branch without a network
	// transport: the existing fixture callback returns the same memory buffer.
	base := geometryJPEG(t, 16, 2)
	mask := editFixturePNG(t, 16, 2, color.White)
	parts, err := geminiEditSourceParts(context.Background(), map[string]any{
		"image": editFixtureData("image/jpeg", base), "mask": editFixtureURL,
	}, editNB3, func(context.Context, string, int) (fetchedImageBytes, error) {
		return fetchedImageBytes{Raw: mask, MimeType: "image/png"}, nil
	}, len(base)+len(mask))
	if err != nil {
		t.Fatal(err)
	}
	geometryCheckParts(t, parts, base, mask)
}

func geometryCheckParts(t *testing.T, parts []*tm.GeminiPart, base, mask []byte) {
	t.Helper()
	if len(parts) != 2 {
		t.Fatalf("got %d parts", len(parts))
	}
	for i, want := range [][]byte{base, mask} {
		p := parts[i]
		if p == nil || p.InlineData == nil || p.ImageMetadata == nil || p.ImageMetadata.ReferenceType != []string{"BASE_IMAGE", "MASK"}[i] {
			t.Fatalf("missing role on part %d", i)
		}
		got, err := base64.StdEncoding.DecodeString(p.InlineData.Data)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("part %d changed bytes", i)
		}
	}
}
