package auditconfig

import (
	"errors"
	"strings"
	"testing"
)

// TestSaveContractEnabledMethodsLockDown 是保存侧（admin/设置写入）契约：
// 启用的配置必须至少选齐一种方法——决策模型（channel_id + model）、OpenAI 块、
// 或任一启用规则里去空白后非空的本地字面词条；半选决策模型一律拒。
// 运行时 ParseConfig 的旧配置容忍（启用+模型留空）不受影响，见 snapshot/runtime_test.go
// 的保存/解析对比测试。
func TestSaveContractEnabledMethodsLockDown(t *testing.T) {
	valid := map[string]string{
		"blank":                          "",
		"null":                           "null",
		"empty object":                   "{}",
		"disabled literal rule":          `{"rules":[{"id":"x","literals":["word"]}]}`,
		"complete decisions":             `{"enabled":true,"channel_id":1,"model":" decisions "}`,
		"complete openai":                `{"enabled":true,"openai":{"channel_id":2,"model":"moderation"}}`,
		"local-only enabled literal":     `{"enabled":true,"rules":[{"id":"local","literals":["  badword  "],"action":"warn","threshold":0.5}]}`,
		"local literal among disabled":   `{"enabled":true,"rules":[{"id":"off","enabled":false,"literals":["x"]},{"id":"on","literals":[" y "]}]}`,
		"all three methods complete":     `{"enabled":true,"channel_id":1,"model":"m","openai":{"channel_id":2,"model":"moderation"},"rules":[{"id":"local","literals":["bad"],"instructions":"q"}]}`,
		"disabled channel-only draft":    `{"enabled":false,"channel_id":3}`,
		"disabled instructions-only":     `{"enabled":false,"rules":[{"id":"x","instructions":"q"}]}`,
		"decisions with literal extras":  `{"enabled":true,"channel_id":1,"model":"m","rules":[{"id":"local","literals":["bad"]}]}`,
		"openai with disabled literal":   `{"enabled":true,"openai":{"channel_id":2,"model":"m"},"rules":[{"id":"off","enabled":false,"literals":["bad"]}]}`,
	}
	for name, raw := range valid {
		t.Run("valid/"+name, func(t *testing.T) {
			if err := Validate(raw); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
		})
	}

	invalid := map[string]string{
		"enabled with no method":              `{"enabled":true}`,
		"channel without model":               `{"enabled":true,"channel_id":1}`,
		"model without channel":               `{"enabled":true,"model":"m"}`,
		"half pair ignores openai":            `{"enabled":true,"channel_id":1,"openai":{"channel_id":2,"model":"moderation"}}`,
		"half pair model with openai":         `{"enabled":true,"model":"m","openai":{"channel_id":2,"model":"moderation"}}`,
		"instructions-only is not a method":   `{"enabled":true,"rules":[{"id":"x","instructions":"q"}]}`,
		"empty literal only":                  `{"enabled":true,"rules":[{"id":"x","literals":["   "]}]}`,
		"whitespace literal with text":        `{"enabled":true,"rules":[{"id":"x","literals":["   "],"instructions":"q"}]}`,
		"disabled rule literal insufficient":  `{"enabled":true,"rules":[{"id":"x","literals":["word"],"enabled":false}]}`,
		"disabled literal plus instructions":  `{"enabled":true,"rules":[{"id":"x","literals":["word"],"enabled":false},{"id":"y","instructions":"q"}]}`,
		"bad scope":                           `{"scope":"invalid"}`,
		"bad action kept checked":             `{"enabled":true,"channel_id":1,"model":"m","rules":[{"id":"x","literals":["w"],"action":"yeet"}]}`,
		"bad threshold kept checked":          `{"rules":[{"id":"x","literals":["w"],"threshold":0}]}`,
		"duplicate rule id kept checked":      `{"rules":[{"id":"x","literals":["a"]},{"id":"x","literals":["b"]}]}`,
		"category threshold kept checked":     `{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":2}}}`,
		"openai half channel kept checked":    `{"enabled":true,"openai":{"model":"m"}}`,
		"openai half model kept checked":      `{"enabled":true,"openai":{"channel_id":1}}`,
	}
	for name, raw := range invalid {
		t.Run("invalid/"+name, func(t *testing.T) {
			err := Validate(raw)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("%s: want ErrInvalidConfig, got %v", raw, err)
			}
		})
	}
}

// 半选决策模型配了 OpenAI 时也必须拒——这是本 lane 补上的洞：之前只在 OpenAI
// 缺省时整段拒，OpenAI 一配好就把「只填渠道/只填模型」静默收下。
func TestSaveContractRejectsHalfDecisionsPairWithOpenAI(t *testing.T) {
	for _, raw := range []string{
		`{"enabled":true,"channel_id":9,"openai":{"channel_id":2,"model":"moderation"}}`,
		`{"enabled":true,"model":"decision-model","openai":{"channel_id":2,"model":"moderation"}}`,
	} {
		err := Validate(raw)
		if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("%s: want ErrInvalidConfig, got %v", raw, err)
		}
		if !strings.Contains(err.Error(), "channel_id and model") {
			t.Fatalf("%s: error should name the missing pair, got %q", raw, err.Error())
		}
	}
}

// 只有 instructions 的规则要送去决策模型，本身不是一种已选齐的方法；本地字面
// 词条才是零上游方法。两者都空时保存必须拒（规则层已先拒）。
func TestSaveContractLocalMethodNeedsEnabledLiteral(t *testing.T) {
	raw := `{"enabled":true,"rules":[{"id":"x","instructions":"q"}]}`
	if err := Validate(raw); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("instructions-only enabled config must be rejected, got %v", err)
	}
	raw = `{"enabled":true,"rules":[{"id":"x","literals":["危险词"]}]}`
	if err := Validate(raw); err != nil {
		t.Fatalf("local-only enabled config must save: %v", err)
	}
}
