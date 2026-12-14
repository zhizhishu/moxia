// Package decisionbase 保存全站共享的决策模型公共底座配置与校验逻辑。
// 思路改编自 gpt-load (MIT, Copyright (c) 2025-2026 GPT-Load Contributors) internal/jev/config.go。
package decisionbase

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	DefaultTimeoutSeconds = 2
	MinTimeoutSeconds     = 1
	MaxTimeoutSeconds     = 60
	MaxModelLen           = 255
)

var ErrInvalidConfig = errors.New("invalid decision_base configuration")

// Config 是全站共享的决策模型底座配置（settings 键 decision_base）。
// 空 JSON / 空串代表未单独配置，读取侧回落兼容旧的 request_audit.channel_id / model。
type Config struct {
	ChannelID      int    `json:"channel_id"`
	Model          string `json:"model"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// EffectiveTimeout 返回生效的决策调用超时；未设置（<=0）时用默认 2 秒。
func (c Config) EffectiveTimeout() time.Duration {
	if c.TimeoutSeconds <= 0 {
		return DefaultTimeoutSeconds * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// Configured 返回底座是否已配置完整的渠道与模型。
func (c Config) Configured() bool {
	return c.ChannelID > 0 && strings.TrimSpace(c.Model) != ""
}

// Decode 严格解析 decision_base 设置文本：拒绝未知字段与尾随内容，校验渠道/模型/超时边界。
func Decode(raw string) (Config, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Config{}, nil
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewBufferString(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Config{}, fmt.Errorf("%w: trailing content", ErrInvalidConfig)
	}
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.ChannelID < 0 {
		return Config{}, fmt.Errorf("%w: channel_id must be >= 0", ErrInvalidConfig)
	}
	if len(cfg.Model) > MaxModelLen || strings.ContainsAny(cfg.Model, "\r\n\x00") {
		return Config{}, fmt.Errorf("%w: model must be <= %d bytes without control chars", ErrInvalidConfig, MaxModelLen)
	}
	if (cfg.ChannelID > 0) != (cfg.Model != "") {
		return Config{}, fmt.Errorf("%w: channel_id and model must both be set or both empty", ErrInvalidConfig)
	}
	if cfg.TimeoutSeconds != 0 && (cfg.TimeoutSeconds < MinTimeoutSeconds || cfg.TimeoutSeconds > MaxTimeoutSeconds) {
		return Config{}, fmt.Errorf("%w: timeout_seconds must be between %d and %d", ErrInvalidConfig, MinTimeoutSeconds, MaxTimeoutSeconds)
	}
	return cfg, nil
}

// Validate 供设置保存侧调用。
func Validate(raw string) error {
	_, err := Decode(raw)
	return err
}
