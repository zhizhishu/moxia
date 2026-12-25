package relay

import (
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// settingString reads a header default from the settings cache, falling back to the
// static default when unset/empty. Legacy default values (the old claude UA 2.1.126 /
// package 0.81.0 / codex UA 0.133.0, etc.) are converged to the current default IN THE
// DB at startup by op.settingLegacyDefaultUpgrades, so the cache never holds them by the
// time this reads — no read-time legacy patching is needed. Keeping the convergence in
// one place (the DB) makes the admin settings display equal to what is actually sent.
func settingString(key dbmodel.SettingKey, fallback string) string {
	value, err := op.SettingGetString(key)
	if err != nil {
		return fallback
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func settingBool(key dbmodel.SettingKey, fallback bool) bool {
	value, err := op.SettingGetBool(key)
	if err != nil {
		return fallback
	}
	return value
}
