// Package setting owns site-setting administration, without HTTP dependencies.
package setting

import (
	"context"
	"errors"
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
		// Read-side brand normalization: a row written by an older build (or carried in
		// by an old backup) shows the current spelling, so the page never has to know
		// both. Pure and idempotent — see model.NormalizeBrandSettingValueOnStartup.
		settings[i].Value = model.NormalizeBrandSettingValueOnStartup(settings[i].Key, settings[i].Value)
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
		// conf.Env is the one env reader: MOXIA_ADMIN_TOKEN first, OCTOPUS_ADMIN_TOKEN
		// only as the legacy fallback, and an explicitly empty MOXIA_ADMIN_TOKEN
		// disables the env token instead of reviving the old one.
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
	// Write-side brand normalization runs before Validate: a legacy spelling that is
	// still accepted on write must be stored in its current form, so the DB never
	// holds two spellings of the same setting.
	setting.Value = model.NormalizeBrandSettingValueOnWrite(setting.Key, setting.Value)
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
	case model.SettingKeyLogMode, model.SettingKeyLogDebugAutoOffHours, model.SettingKeyLogDebugSince:
		op.LogModeOnSettingChanged(setting.Key)
	}
	return setting, nil
}
