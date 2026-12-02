package snapshot

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/zhizhishu/octopus/internal/model"
)

// The op caches themselves publish snapshots: no second store can lag a write,
// and direct cache writes in legacy tests remain visible without InitCache.
var Channels = NewCache[int, model.Channel](cloneChannel)
var FingerprintProfiles = NewCache[int, model.FingerprintProfile](cloneProfile)
var Settings = NewCache[model.SettingKey, string](nil)

func ChannelGet(id int) (*model.Channel, error) {
	v, ok := Channels.Get(id)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	return &v, nil
}
func FingerprintProfileGet(id int) (model.FingerprintProfile, bool) {
	if id <= 0 {
		return model.FingerprintProfile{}, false
	}
	return FingerprintProfiles.Get(id)
}
func SettingGetString(key model.SettingKey) (string, error) {
	v, ok := Settings.Get(key)
	if !ok {
		return "", fmt.Errorf("setting not found")
	}
	return v, nil
}
func SettingGetBool(key model.SettingKey) (bool, error) {
	v, err := SettingGetString(key)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(v)
}

// RegisterInstanceSeed preserves op's existing process-cached, persisted seed.
// Registration does not evaluate the provider (in particular under settingWriteMu).
type seedProvider struct{ get func() string }

var instanceSeedProvider atomic.Pointer[seedProvider]

func RegisterInstanceSeed(get func() string) { instanceSeedProvider.Store(&seedProvider{get: get}) }

var fallbackSeedOnce sync.Once
var fallbackSeed string

func instanceSeed() string {
	if p := instanceSeedProvider.Load(); p != nil && p.get != nil {
		return p.get()
	}
	fallbackSeedOnce.Do(func() {
		if v, err := SettingGetString(model.SettingKeyFingerprintInstanceID); err == nil && strings.TrimSpace(v) != "" {
			fallbackSeed = strings.TrimSpace(v)
			return
		}
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			sum := sha256.Sum256([]byte("octopus:fingerprint:instance:fallback-seed"))
			fallbackSeed = hex.EncodeToString(sum[:])
		} else {
			fallbackSeed = hex.EncodeToString(buf)
		}
	})
	return fallbackSeed
}
func ClaudeFingerprintDeviceIDForSeed(seed string) string {
	seed = strings.TrimSpace(seed)
	if seed == "" {
		seed = instanceSeed()
	}
	sum := sha256.Sum256([]byte("octopus:claude:device:" + seed))
	return hex.EncodeToString(sum[:])
}
func CodexInstallationIDForSeed(seed string) string {
	seed = strings.TrimSpace(seed)
	if seed == "" {
		seed = instanceSeed()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("octopus:codex:installation:"+seed)).String()
}
func ClaudeFingerprintDeviceID() string { return ClaudeFingerprintDeviceIDForSeed("") }
func CodexInstallationID() string       { return CodexInstallationIDForSeed("") }

func clonePointer[T any](v *T) *T {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}
func cloneProfile(v model.FingerprintProfile) model.FingerprintProfile {
	v.ClaudeStabilize = clonePointer(v.ClaudeStabilize)
	return v
}
func cloneSlice[T any](v []T) []T {
	if v == nil {
		return nil
	}
	out := make([]T, len(v))
	copy(out, v)
	return out
}
func cloneChannel(v model.Channel) model.Channel {
	v.BaseUrls = cloneSlice(v.BaseUrls)
	v.Keys = cloneSlice(v.Keys)
	v.DiscoveredModels = cloneSlice(v.DiscoveredModels)
	v.SelectedModels = cloneSlice(v.SelectedModels)
	v.CustomHeader = cloneSlice(v.CustomHeader)
	v.Capabilities = cloneSlice(v.Capabilities)
	if v.ModelMapping != nil {
		m := make(map[string]string, len(v.ModelMapping))
		for k, value := range v.ModelMapping {
			m[k] = value
		}
		v.ModelMapping = m
	}
	v.ParamOverride = clonePointer(v.ParamOverride)
	v.ChannelProxy = clonePointer(v.ChannelProxy)
	v.MatchRegex = clonePointer(v.MatchRegex)
	v.Stats = clonePointer(v.Stats)
	v.BatchImage = clonePointer(v.BatchImage)
	if v.BatchImage != nil {
		v.BatchImage.Models = cloneSlice(v.BatchImage.Models)
	}
	return v
}

// AuditRecorder is a synchronous per-row insertion port. A nil recorder/store is
// a no-op, matching relay's historical no-DB behavior; errors stay at the caller.
type AuditRecorder interface {
	// Begin captures the current store once for all rows; nil means no store.
	Begin() func(*model.RequestAuditRecord) error
}
type auditRecorderRegistration struct{ recorder AuditRecorder }

var auditRecorder atomic.Pointer[auditRecorderRegistration]

func RegisterAuditRecorder(recorder AuditRecorder) {
	auditRecorder.Store(&auditRecorderRegistration{recorder: recorder})
}
func CurrentAuditRecorder() AuditRecorder {
	if r := auditRecorder.Load(); r != nil {
		return r.recorder
	}
	return nil
}
