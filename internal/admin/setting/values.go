// Package setting owns site-setting administration, without HTTP dependencies.
package setting

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/conf"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

type Invalid struct{ Cause error }

func (e *Invalid) Error() string { return e.Cause.Error() }
func (e *Invalid) Unwrap() error { return e.Cause }

func IsInvalid(err error) bool {
	var target *Invalid
	return errors.As(err, &target)
}

func List(ctx context.Context) ([]model.Setting, error) {
	settings, err := op.SettingList(ctx)
	if err != nil {
		return nil, err
	}
	for i := range settings {
		if model.IsSecretSettingKey(settings[i].Key) && settings[i].Value != "" {
			settings[i].Value = model.SettingSecretMaskValue
		}
		if settings[i].Key == model.SettingKeyProxyURL {
			settings[i].Value = model.RedactProxyURLPassword(settings[i].Value)
		}
	}
	return settings, nil
}

// AdminToken resolves the source without exposing an environment credential.
// The caller must enforce real administrator login before calling this method.
func AdminToken() (value, source string, err error) {
	value, err = op.SettingGetString(model.SettingKeyAdminToken)
	if err != nil {
		return "", "", err
	}
	value = strings.TrimSpace(value)
	source = "none"
	switch {
	case value != "":
		source = "setting"
	case strings.TrimSpace(conf.Env("ADMIN_TOKEN")) != "":
		// conf.Env reads only MOXIA_ADMIN_TOKEN; an explicit empty value disables it.
		source = "env"
		value = ""
	}
	return value, source, nil
}

// Save keeps write-before-side-effects ordering. updateInterval is the narrow
// task scheduler capability; the service does not import task execution.
func Save(ctx context.Context, setting model.Setting, updateInterval func(string, time.Duration)) (model.Setting, error) {
	// IsSecretMaskValue accepts BOTH the current and the pre-rename sentinel: an old
	// frontend, a cached response or an old backup that echoes __OCTOPUS_SECRET_KEPT__
	// must never be persisted over a real stored secret.
	if model.IsSecretSettingKey(setting.Key) && model.IsSecretMaskValue(setting.Value) {
		return setting, nil
	}
	if setting.Key == model.SettingKeyProxyURL {
		stored, _ := op.SettingGetString(model.SettingKeyProxyURL)
		setting.Value = model.MergeProxyURLPassword(setting.Value, stored)
	}
	if err := setting.Validate(); err != nil {
		return setting, &Invalid{Cause: err}
	}
	if err := op.SettingSetString(setting.Key, setting.Value); err != nil {
		return setting, err
	}
	if setting.Key == model.SettingKeyRouteModeOverride {
		setting.Value = model.NormalizeRouteModeOverride(setting.Value)
	}
	switch setting.Key {
	case model.SettingKeyModelInfoUpdateInterval:
		hours, err := strconv.Atoi(setting.Value)
		if err != nil {
			return setting, &Invalid{Cause: err}
		}
		updateInterval(string(setting.Key), time.Duration(hours)*time.Hour)
	case model.SettingKeySyncLLMInterval:
		hours, err := strconv.Atoi(setting.Value)
		if err != nil {
			return setting, &Invalid{Cause: err}
		}
		updateInterval(string(setting.Key), time.Duration(hours)*time.Hour)
	case model.SettingKeyRelayLogKeepPeriod, model.SettingKeyRelayLogMaxStorageGB:
		if err := op.RelayLogSaveDBTask(ctx); err != nil {
			return setting, err
		}
	case model.SettingKeyStatsKeepPeriod:
		// 保存后立即按新的保留天数清理，与日志清理开关无关。
		if err := op.StatsUsageRollupCleanup(ctx); err != nil {
			return setting, err
		}
	case model.SettingKeyRedactAuditKeepDays:
		// 校验与 model.Setting.Validate 同口径（0..90 整数）；真正落设置与
		// 「改为 0 时清空已存片段」的副作用统一走 op 的入口，避免两套写法。
		days, err := strconv.Atoi(strings.TrimSpace(setting.Value))
		if err != nil || days < 0 || days > model.RedactAuditKeepDaysMax {
			return setting, &Invalid{Cause: fmt.Errorf("%s must be an integer between 0 and %d", setting.Key, model.RedactAuditKeepDaysMax)}
		}
		if err := op.RedactAuditSetKeepDays(ctx, days); err != nil {
			return setting, err
		}
	case model.SettingKeyLogMode, model.SettingKeyLogDebugAutoOffHours, model.SettingKeyLogDebugSince:
		op.LogModeOnSettingChanged(setting.Key)
	}
	return setting, nil
}
