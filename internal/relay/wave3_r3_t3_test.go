package relay

import (
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3R3WildcardHoldTracksEachContributingKey(t *testing.T) {
	for _, tc := range []struct {
		name          string
		aCooldown     time.Duration
		bCooldown     time.Duration
		rotateKey     string
		remainingMin  time.Duration
		remainingMax  time.Duration
		remainingRule string
	}{
		{
			name:          "rotate_longer_contributor_keeps_sibling_shorter_hold",
			aCooldown:     2 * time.Hour,
			bCooldown:     time.Hour,
			rotateKey:     "A",
			remainingMin:  50 * time.Minute,
			remainingMax:  70 * time.Minute,
			remainingRule: "custom.r3_contrib_b",
		},
		{
			name:          "rotate_last_longest_contributor_keeps_sibling_hold",
			aCooldown:     time.Hour,
			bCooldown:     2 * time.Hour,
			rotateKey:     "B",
			remainingMin:  50 * time.Minute,
			remainingMax:  70 * time.Minute,
			remainingRule: "custom.r3_contrib_a",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayChannelGateDB(t)
			balancer.ResetRuntimeTelemetry()
			const modelName = "wave3-r3-wildcard-contrib-model"
			ch := dbmodel.Channel{
				Name: "wave3-r3-wildcard-contrib", Type: outbound.OutboundTypeOpenAIChat,
				Enabled: true, Model: modelName,
				Keys: []dbmodel.ChannelKey{
					{Enabled: true, ChannelKey: "wave3-r3-contrib-A"},
					{Enabled: true, ChannelKey: "wave3-r3-contrib-B"},
				},
			}
			if err := op.ChannelCreate(&ch, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}
			t.Cleanup(func() {
				balancer.ResetScoped(ch.ID, 0, "")
				balancer.ResetRuntimeTelemetry()
			})
			loaded, err := op.ChannelGet(ch.ID, ctx)
			if err != nil || loaded == nil || len(loaded.Keys) != 2 {
				t.Fatalf("load channel: %v %#v", err, loaded)
			}
			keyA, keyB := loaded.Keys[0], loaded.Keys[1]

			decisionA := errorjudge.Decision{
				RuleID: "custom.r3_contrib_a", ChannelEffect: errorjudge.EffectCooldownChannel,
				Cooldown: tc.aCooldown, Reason: "A channel hold",
			}
			applyErrorDecisionEffects(decisionA, ch.ID, keyA.ID, modelName, "chat", "", keyA, false)
			decisionB := errorjudge.Decision{
				RuleID: "custom.r3_contrib_b", ChannelEffect: errorjudge.EffectCooldownChannel,
				Cooldown: tc.bCooldown, Reason: "B channel hold",
			}
			applyErrorDecisionEffects(decisionB, ch.ID, keyB.ID, modelName, "chat", "", keyB, false)

			if tripped, _ := balancer.IsTrippedScoped(ch.ID, keyA.ID, "other-model", "chat", ""); !tripped {
				t.Fatal("precondition: channel wildcard hold missing for key A")
			}
			if tripped, _ := balancer.IsTrippedScoped(ch.ID, keyB.ID, "other-model", "chat", ""); !tripped {
				t.Fatal("precondition: channel wildcard hold missing for key B")
			}

			rev := loaded.ConfigRevision
			rotateID := keyA.ID
			nextMaterial := "wave3-r3-contrib-A2"
			if tc.rotateKey == "B" {
				rotateID = keyB.ID
				nextMaterial = "wave3-r3-contrib-B2"
			}
			rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
				ID: ch.ID, ExpectedRevision: &rev,
				KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: rotateID, ChannelKey: &nextMaterial}},
			}, ctx)
			if err != nil {
				t.Fatalf("rotate key %s: %v", tc.rotateKey, err)
			}
			var newA, liveB dbmodel.ChannelKey
			for _, key := range rotated.Keys {
				if key.ID == keyA.ID {
					newA = key
				}
				if key.ID == keyB.ID {
					liveB = key
				}
			}
			if tc.rotateKey == "A" {
				if newA.CredentialGeneration == keyA.CredentialGeneration || liveB.CredentialGeneration != keyB.CredentialGeneration {
					t.Fatalf("unexpected generations after A rotation: newA=%+v liveB=%+v", newA, liveB)
				}
			} else if liveB.CredentialGeneration == keyB.CredentialGeneration || newA.CredentialGeneration != keyA.CredentialGeneration {
				t.Fatalf("unexpected generations after B rotation: newA=%+v liveB=%+v", newA, liveB)
			}

			tripped, remaining := balancer.IsTrippedScoped(ch.ID, keyA.ID, "other-model", "chat", "")
			if !tripped {
				t.Fatalf("rotating key %s cleared the sibling's still-active channel wildcard hold", tc.rotateKey)
			}
			if remaining < tc.remainingMin || remaining > tc.remainingMax {
				t.Fatalf("remaining channel hold = %v, want %v..%v (sibling contribution deadline)", remaining, tc.remainingMin, tc.remainingMax)
			}
			views := balancer.ListChannelCircuits(ch.ID)
			if len(views) != 1 || views[0].KeyID != 0 || views[0].Model != "*" || views[0].State != "held" || views[0].Reason != tc.remainingRule {
				t.Fatalf("wildcard hold views after rotation = %+v, want reason %q", views, tc.remainingRule)
			}

			// Retire the remaining contributor too: the wildcard hold must vanish.
			secondRev := rotated.ConfigRevision
			remainingID := keyB.ID
			remainingMaterial := "wave3-r3-contrib-B3"
			if tc.rotateKey == "B" {
				remainingID = keyA.ID
				remainingMaterial = "wave3-r3-contrib-A3"
			}
			if _, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
				ID: ch.ID, ExpectedRevision: &secondRev,
				KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: remainingID, ChannelKey: &remainingMaterial}},
			}, ctx); err != nil {
				t.Fatalf("rotate remaining contributor: %v", err)
			}
			if tripped, _ := balancer.IsTrippedScoped(ch.ID, keyA.ID, "other-model", "chat", ""); tripped {
				t.Fatal("wildcard hold survived after every contributing key was retired")
			}
			if views := balancer.ListChannelCircuits(ch.ID); len(views) != 0 {
				t.Fatalf("wildcard hold views after retiring all contributors = %+v", views)
			}
		})
	}
}
