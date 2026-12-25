package balancer

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestStickyGenerationValidationRejectsRotatedKey(t *testing.T) {
	group := model.Group{
		Mode:            model.GroupModeFailover,
		SessionKeepTime: 300,
		Items: []model.GroupItem{
			{ChannelID: 1, ModelName: "m", Priority: 1, Weight: 1},
			{ChannelID: 2, ModelName: "m", Priority: 1, Weight: 1},
		},
	}
	// Sticky points at channel 2 key 22 generation 1.
	SetStickyWithSessionKeyGeneration(9, "m", "session-gen", 2, 22, 1)

	// After rotation channel 2's key 22 is generation 2: stale sticky must be ignored.
	rotated := group
	rotated.Items = append([]model.GroupItem(nil), group.Items...)
	rotated.Items[1].ChannelCredentialGeneration = 2
	rotated.Items[1].ChannelKeyGenerations = map[int]int{22: 2}
	it := NewIteratorWithSessionKey(rotated, 9, "m", "session-gen")
	if !it.Next() {
		t.Fatal("expected candidate")
	}
	if it.Item().ChannelID != 1 || it.IsSticky() {
		t.Fatalf("stale generation sticky must not steer routing: first=%d sticky=%v", it.Item().ChannelID, it.IsSticky())
	}

	// Matching generation still prioritizes channel 2.
	current := group
	current.Items = append([]model.GroupItem(nil), group.Items...)
	current.Items[1].ChannelCredentialGeneration = 1
	current.Items[1].ChannelKeyGenerations = map[int]int{22: 1}
	it = NewIteratorWithSessionKey(current, 9, "m", "session-gen")
	if !it.Next() {
		t.Fatal("expected candidate")
	}
	if it.Item().ChannelID != 2 || !it.IsSticky() {
		t.Fatalf("matching generation sticky lost: first=%d sticky=%v", it.Item().ChannelID, it.IsSticky())
	}

	// Legacy sticky entries (generation 0) keep their historical behaviour.
	SetStickyWithSessionKey(9, "m", "session-legacy", 2, 22)
	it = NewIteratorWithSessionKey(rotated, 9, "m", "session-legacy")
	if !it.Next() || it.Item().ChannelID != 2 || !it.IsSticky() {
		t.Fatalf("legacy sticky must remain compatible: first=%d sticky=%v", it.Item().ChannelID, it.IsSticky())
	}
	_ = time.Second
}
