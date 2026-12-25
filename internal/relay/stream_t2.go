package relay

import (
	"bytes"
	"encoding/json"
	"time"
)

// usageScannerT2 scans every complete "usage":{...} object in a stream payload
// instead of stopping at the first one. Upstreams report cumulative usage across
// multiple frames (for example 1 -> 10 tokens); the final settlement must use
// the latest/largest authoritative snapshot.
type usageScannerT2 struct {
	matchIdx       int
	waitForObject  bool
	collecting     bool
	discarding     bool
	braceDepth     int
	inString       bool
	escape         bool
	buf            bytes.Buffer
	usage          *imagesUsage
	maxCollectSize int
}

func newUsageScannerT2() *usageScannerT2 {
	return &usageScannerT2{maxCollectSize: 64 * 1024}
}

func (s *usageScannerT2) Feed(p []byte) {
	if len(p) == 0 {
		return
	}
	const pat = `"usage":`
	for _, b := range p {
		if s.collecting {
			if !s.discarding {
				if s.buf.Len() < s.maxCollectSize {
					s.buf.WriteByte(b)
				} else {
					s.discarding = true
					s.buf.Reset()
				}
			}
			if s.inString {
				if s.escape {
					s.escape = false
				} else if b == '\\' {
					s.escape = true
				} else if b == '"' {
					s.inString = false
				}
				continue
			}
			if b == '"' {
				s.inString = true
				continue
			}
			switch b {
			case '{':
				s.braceDepth++
			case '}':
				s.braceDepth--
				if s.braceDepth == 0 {
					if !s.discarding {
						var u imagesUsage
						if err := json.Unmarshal(s.buf.Bytes(), &u); err == nil {
							s.observe(&u)
						}
					}
					s.collecting = false
					s.discarding = false
					s.buf.Reset()
					s.inString = false
					s.escape = false
					s.braceDepth = 0
					s.waitForObject = false
					s.matchIdx = 0
				}
			}
			continue
		}

		if s.waitForObject {
			if b == '{' {
				s.collecting = true
				s.braceDepth = 1
				s.buf.Reset()
				s.buf.WriteByte('{')
				s.inString = false
				s.escape = false
				s.waitForObject = false
				s.discarding = false
				continue
			}
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			s.waitForObject = false
		}

		if b == pat[s.matchIdx] {
			s.matchIdx++
			if s.matchIdx == len(pat) {
				s.waitForObject = true
				s.matchIdx = 0
			}
			continue
		}
		if b == pat[0] {
			s.matchIdx = 1
		} else {
			s.matchIdx = 0
		}
	}
}

func (s *usageScannerT2) observe(u *imagesUsage) {
	if u == nil {
		return
	}
	if s.usage == nil || usageMagnitudeT2(u) >= usageMagnitudeT2(s.usage) {
		copied := *u
		s.usage = &copied
	}
}

func usageMagnitudeT2(u *imagesUsage) int64 {
	if u == nil {
		return 0
	}
	total := int64(u.InputTokenCount() + u.OutputTokenCount() + u.CacheReadTokenCount() + u.CacheWriteTokenCount())
	if int64(u.TotalTokens) > total {
		total = int64(u.TotalTokens)
	}
	return total
}

func (s *usageScannerT2) Usage() *imagesUsage {
	if s == nil {
		return nil
	}
	return s.usage
}

// rawStreamDeliveryTracker separates "the downstream stream is committed and
// must not be retried" from "real model content was delivered and may be
// billed". A synthesized/sanitized upstream error frame commits the stream but
// is not model content, so an error-only first frame never bills its usage.
type rawStreamDeliveryTracker struct {
	metrics     *rawProtocolRelayMetrics
	committed   bool
	realContent bool
}

func (t *rawStreamDeliveryTracker) SetFirstTokenTime(at time.Time) {
	if t == nil {
		return
	}
	t.committed = true
	t.realContent = true
	if t.metrics != nil {
		t.metrics.SetFirstTokenTime(at)
	}
}

func (t *rawStreamDeliveryTracker) recordDownstreamCommit() {
	if t == nil {
		return
	}
	t.committed = true
}
