// Content-defined chunking of relay log bodies, adapted from the CDC approach
// used by axonhub (https://github.com/looplj/axonhub), licensed under Apache-2.0.
package op

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/zhizhishu/moxia/internal/model"
)

const (
	RelayLogBodyChunkThreshold = 32 * 1024
	RelayLogBodyChunkMin       = 4 * 1024
	RelayLogBodyChunkMax       = 48 * 1024
	RelayLogBodySentinelPrefix = "__moxia_cdc_zstd_v1__:"
	relayLogBodyChunkMask      = (1 << 14) - 1
	relayLogBodyEncodingRaw    = 0
	relayLogBodyEncodingZstd   = 1
)

type relayBodyManifest struct {
	Version int      `json:"v"`
	Raw     int      `json:"raw"`
	SHA256  string   `json:"sha256"`
	Chunks  []string `json:"chunks"`
}

var relayBodyGear = func() (gear [256]uint64) {
	var seed uint64
	for i := range gear {
		seed += 0x9e3779b97f4a7c15
		x := seed
		x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
		x = (x ^ x>>27) * 0x94d049bb133111eb
		gear[i] = x ^ x>>31
	}
	return
}()

var relayBodyEncoder = sync.OnceValue(func() *zstd.Encoder {
	// WithWindowSize requires a power of two. Single-segment frames have
	// an effective window equal to their input size (at most 48 KiB).
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(1)),
		zstd.WithAllLitEntropyCompression(true), zstd.WithEncoderConcurrency(2),
		zstd.WithWindowSize(64*1024), zstd.WithSingleSegment(true),
		zstd.WithEncoderCRC(true), zstd.WithLowerEncoderMem(true))
	if err != nil {
		panic(err)
	}
	return enc
})

var relayBodyDecoder = sync.OnceValue(func() *zstd.Decoder {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(2), zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(RelayLogBodyChunkMax), zstd.WithDecoderMaxMemory(RelayLogBodyChunkMax),
		zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		panic(err)
	}
	return dec
})

func relayBodyDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func relayBodyFields(row *model.RelayLog) [3]*string {
	return [3]*string{&row.RequestContent, &row.UpstreamRequestBody, &row.ResponseContent}
}

func relayBodyExternal(raw string) bool {
	return strings.HasPrefix(raw, RelayLogBodySentinelPrefix)
}

// Non-object text with the reserved prefix can be a literal legacy value.
// Object-shaped markers are parsed strictly; malformed objects are not expanded.
func relayBodyCandidate(s string) bool {
	return relayBodyExternal(s) && strings.HasPrefix(strings.TrimLeft(s[len(RelayLogBodySentinelPrefix):], " \t\r\n"), "{")
}

func relayLogPrepareBatchBodies(rows []model.RelayLog, nowUnix int64) ([]model.RelayLog, []model.RelayLogBodyChunk, []model.RelayLogBodyRef) {
	out := make([]model.RelayLog, len(rows))
	copy(out, rows)
	type pair struct {
		id   int64
		hash string
	}
	var chunks []model.RelayLogBodyChunk
	var refs []model.RelayLogBodyRef
	known := make(map[string]struct{})
	linked := make(map[pair]struct{})
	for i := range out {
		for _, field := range relayBodyFields(&out[i]) {
			if len(*field) < RelayLogBodyChunkThreshold || relayBodyExternal(*field) {
				continue
			}
			raw := []byte(*field)
			m := relayBodyManifest{Version: 1, Raw: len(raw), SHA256: relayBodyDigest(raw)}
			var ends []int
			var fp uint64
			start := 0
			for pos, c := range raw {
				fp = (fp << 1) + relayBodyGear[c]
				end := pos + 1
				size := end - start
				if end != len(raw) && size < RelayLogBodyChunkMax && (size < RelayLogBodyChunkMin || fp&relayLogBodyChunkMask != 0) {
					continue
				}
				m.Chunks = append(m.Chunks, relayBodyDigest(raw[start:end]))
				ends = append(ends, end)
				start, fp = end, 0
			}
			manifest, _ := json.Marshal(m) // fixed primitive fields only
			if len(manifest)+len(RelayLogBodySentinelPrefix) >= len(raw) {
				continue
			}
			*field = RelayLogBodySentinelPrefix + string(manifest)
			start = 0
			for j, h := range m.Chunks {
				b := raw[start:ends[j]]
				start = ends[j]
				if _, ok := known[h]; !ok {
					data, enc := relayBodyEncoder().EncodeAll(b, nil), relayLogBodyEncodingZstd
					if len(data) >= len(b) {
						data, enc = b, relayLogBodyEncodingRaw
					}
					chunks = append(chunks, model.RelayLogBodyChunk{Hash: h, Encoding: enc,
						RawSize: len(b), StoredSize: len(data), Data: data, CreatedAt: nowUnix})
					known[h] = struct{}{}
				}
				key := pair{out[i].ID, h}
				if _, ok := linked[key]; !ok && key.id > 0 {
					refs = append(refs, model.RelayLogBodyRef{LogID: key.id, Hash: h})
					linked[key] = struct{}{}
				}
			}
		}
	}
	return out, chunks, refs
}

func relayBodyValidHash(s string) bool {
	return len(s) == sha256.Size*2 && strings.Trim(s, "0123456789abcdef") == ""
}

func relayBodyParse(s string) (relayBodyManifest, error) {
	var m relayBodyManifest
	if err := json.Unmarshal([]byte(s[len(RelayLogBodySentinelPrefix):]), &m); err != nil {
		return m, fmt.Errorf("relay body: invalid manifest: %w", err)
	}
	if m.Version != 1 || m.Raw < RelayLogBodyChunkThreshold || !relayBodyValidHash(m.SHA256) ||
		len(m.Chunks) < 1+(m.Raw-1)/RelayLogBodyChunkMax || len(m.Chunks) > 1+(m.Raw-1)/RelayLogBodyChunkMin {
		return m, fmt.Errorf("relay body: inconsistent manifest")
	}
	for _, h := range m.Chunks {
		if !relayBodyValidHash(h) {
			return m, fmt.Errorf("relay body: invalid chunk hash")
		}
	}
	return m, nil
}

func relayBodyDecodeChunk(c model.RelayLogBodyChunk) ([]byte, error) {
	if len(c.Data) == 0 || len(c.Data) > RelayLogBodyChunkMax || c.RawSize < 1 || c.RawSize > RelayLogBodyChunkMax {
		return nil, fmt.Errorf("relay body: invalid size for chunk %s", c.Hash)
	}
	data := c.Data
	switch c.Encoding {
	case relayLogBodyEncodingRaw:
	case relayLogBodyEncodingZstd:
		var err error
		data, err = relayBodyDecoder().DecodeAll(c.Data, make([]byte, 0, c.RawSize))
		if err != nil {
			return nil, fmt.Errorf("relay body: decode chunk %s: %w", c.Hash, err)
		}
	default:
		return nil, fmt.Errorf("relay body: invalid encoding %d", c.Encoding)
	}
	if len(data) != c.RawSize || relayBodyDigest(data) != c.Hash {
		return nil, fmt.Errorf("relay body: size or SHA-256 mismatch for chunk %s", c.Hash)
	}
	return data, nil
}

func relayBodyAssemble(m relayBodyManifest, pieces map[string][]byte) (string, error) {
	digest := sha256.New()
	total := 0
	for _, h := range m.Chunks {
		b := pieces[h]
		if len(b) == 0 {
			return "", fmt.Errorf("relay body: missing or invalid chunk %s", h)
		}
		if len(b) > m.Raw-total {
			return "", fmt.Errorf("relay body: exceeds manifest length")
		}
		total += len(b)
		digest.Write(b)
	}
	if total != m.Raw || hex.EncodeToString(digest.Sum(nil)) != m.SHA256 {
		return "", fmt.Errorf("relay body: length or SHA-256 mismatch for body")
	}
	// Never reserve memory from an unverified manifest length.
	var body strings.Builder
	body.Grow(total)
	for _, h := range m.Chunks {
		body.Write(pieces[h])
	}
	return body.String(), nil
}
