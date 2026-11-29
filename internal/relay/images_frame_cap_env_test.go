package relay

import "testing"

// Fusion 终审中危：整帧上限必须跟随 OCTOPUS_RELAY_MAX_SSE_EVENT_SIZE 的生效值，
// 而不是 init 前拍下的默认副本。
func TestImagesSSEFrameFlushBytesFollowsRuntimeOverride(t *testing.T) {
	original := maxSSEEventSize
	t.Cleanup(func() { maxSSEEventSize = original })

	maxSSEEventSize = 64 * 1024 * 1024
	if got := imagesSSEFrameFlushBytes(); got != 64*1024*1024 {
		t.Errorf("frame cap = %d after overriding the reader cap to 64 MiB, want 67108864", got)
	}
	maxSSEEventSize = 4 * 1024 * 1024
	if got := imagesSSEFrameFlushBytes(); got != 4*1024*1024 {
		t.Errorf("frame cap = %d after overriding the reader cap to 4 MiB, want 4194304", got)
	}
}
