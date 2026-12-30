package assistant

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxMemories = 24

// A technical question about a token is not a credential assignment. Keep
// explicit assignments and token-shaped strings independent of this wording.
var credentialValue = regexp.MustCompile(`(?i)(?:密码|口令|密钥|令牌|秘钥|私钥|(?:api|access|secret)[ _-]?key|authorization|password|passwd|token|cookie|secret)["' ]*[:=：]|(?:sk[-_]|gh[pousr]_|github_pat_|xox[baprs]-|AKIA|AIza)[a-z0-9_.-]{6,}`)
var credentialClause = regexp.MustCompile(`(?i)(?:密码|口令|密钥|令牌|秘钥|私钥|(?:api|access|secret)[ _-]?key|authorization|password|passwd|token|cookie|secret)["' ]*[是为]\s*`)
var technicalQuestion = regexp.MustCompile(`^(?:什么|怎么|怎样|如何|哪个|哪些|哪种|多少|何时|何处|否|不是|啥|何|一种|一个|一段|一串|用来|指|由|用作|模型|衡量|文本|表示|身份|用户|必要|可选)`)

func hasCredentialValue(text string) bool {
	if credentialValue.MatchString(text) {
		return true
	}
	for _, p := range credentialClause.FindAllStringIndex(text, -1) {
		// In 为什么, the separator 为 is itself the first character.
		tail := text[p[1]:]
		if tail != "" && !technicalQuestion.MatchString(tail) {
			return true
		}
	}
	return false
}

var (
	ErrPreference      = errors.New("偏好无效，请选择资料范围并填写不含凭据或网址的短句（最多 240 字）")
	ErrPreferenceLimit = errors.New("此范围的偏好已满，请先删除旧偏好")
	privatePattern     = regexp.MustCompile(`(?i)(?:\b(?:api[-_ ]?key|secret|token|password|cookie|密码|口令|密钥)[\s"']*[:=：]|\bbearer\s+\S+|\bsk-[\w-]{8,}|\beyJ[\w-]+\.eyJ[\w-]+\.)`)
)

func memoryScope(scope string) (string, error) {
	switch scope {
	case evidenceScopeAuditRecord:
		return evidenceScopeAudit, nil
	case "personal", evidenceScopeOverview, evidenceScopeAudit, evidenceScopeChannels, evidenceScopePrompts, evidenceScopeDetection, evidenceScopeLogs:
		return scope, nil
	default:
		return "", ErrPreference
	}
}

func validPreference(text string) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= 240 && !strings.ContainsFunc(text, unicode.IsControl) && !privatePattern.MatchString(text) && !hasCredentialValue(text) && evidenceSanitizeSample(text) == text
}

func ListMemories(ctx context.Context, adminID int, scope string) ([]model.AssistantMemory, error) {
	scope, err := memoryScope(scope)
	if err != nil || adminID <= 0 {
		return nil, ErrPreference
	}
	rows := []model.AssistantMemory{}
	err = db.GetDB().WithContext(ctx).Where("admin_id = ? AND scope = ?", adminID, scope).Order("updated_at DESC, id DESC").Limit(maxMemories).Find(&rows).Error
	return rows, err
}

func SaveMemory(ctx context.Context, adminID int, scope string, id uint, text string) (model.AssistantMemory, error) {
	scope, err := memoryScope(scope)
	text = strings.TrimSpace(text)
	if err != nil || adminID <= 0 || !validPreference(text) {
		return model.AssistantMemory{}, ErrPreference
	}
	var value model.AssistantMemory
	err = db.WriteTx(ctx, func(tx *gorm.DB) error {
		// Lock the owner to bound concurrent inserts, including the first one.
		var owner model.User
		q := tx.Select("id", "role", "status")
		if !db.IsSQLite(tx) {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Where("id = ?", adminID).Take(&owner).Error; err != nil {
			return err
		}
		owner.Normalize()
		if !owner.IsActive() || !owner.IsAdmin() {
			return ErrPreference
		}
		byOwner := tx.Model(&model.AssistantMemory{}).Where("admin_id = ? AND scope = ?", adminID, scope)
		value = model.AssistantMemory{AdminID: adminID, Scope: scope, Text: text}
		if id == 0 {
			var n int64
			if err := byOwner.Count(&n).Error; err != nil {
				return err
			}
			if n >= maxMemories {
				return ErrPreferenceLimit
			}
			if err := tx.Create(&value).Error; err != nil {
				return err
			}
		} else {
			var saved model.AssistantMemory
			if err := byOwner.Where("id = ?", id).Take(&saved).Error; err != nil {
				return err
			}
			value = saved
			if err := tx.Model(&value).Where("admin_id = ? AND scope = ?", adminID, scope).Update("text", text).Error; err != nil {
				return err
			}
		}
		// Pin the timestamp actually persisted (precision differs by dialect).
		return tx.Where("id = ? AND admin_id = ?", value.ID, adminID).Take(&value).Error
	})
	return value, err
}

func ForgetMemory(ctx context.Context, adminID int, id uint) error {
	if adminID <= 0 || id == 0 {
		return ErrPreference
	}
	return db.WriteTx(ctx, func(tx *gorm.DB) error {
		q := tx.Where("admin_id = ? AND id = ?", adminID, id).Delete(&model.AssistantMemory{})
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// Resolve explicitly selected IDs again for each send. Missing/deleted items,
// duplicates and cross-scope selections fail closed before any model request.
func SelectedMemory(ctx context.Context, adminID int, scope string, ids []uint) ([]string, error) {
	return CheckedMemory(ctx, adminID, scope, ids, nil)
}

// A saved preference never travels to a model just because it exists. The UI
// reuses only confirmed IDs and their revisions for the selected chat target.
// Older clients can still attach their own explicit, scoped selection.
var ErrMemoryChanged = errors.New("记忆已改变，请重新核对后发送")

func CheckedMemory(ctx context.Context, adminID int, scope string, ids []uint, versions map[string]time.Time) ([]string, error) {
	if scope == evidenceScopeNone {
		scope = "personal"
	}
	scope, err := memoryScope(scope)
	if err != nil || len(ids) > 3 || adminID <= 0 {
		return nil, ErrPreference
	}
	if versions != nil && len(versions) != len(ids) {
		return nil, ErrMemoryChanged
	}
	var rows []model.AssistantMemory
	if err := db.GetDB().WithContext(ctx).Where("admin_id = ? AND scope IN ? AND id IN ?", adminID, []string{scope, "personal"}, ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	if versions != nil {
		if len(rows) != len(ids) {
			return nil, ErrMemoryChanged
		}
		for _, row := range rows {
			v, ok := versions[strconv.FormatUint(uint64(row.ID), 10)]
			if !ok || v.IsZero() || !row.UpdatedAt.Equal(v) {
				return nil, ErrMemoryChanged
			}
		}
	}
	if len(rows) != len(ids) {
		return nil, ErrPreference
	}
	index := map[uint]string{}
	for _, row := range rows {
		index[row.ID] = row.Text
	}
	lines := make([]string, 0, len(rows))
	for _, id := range ids {
		if !validPreference(index[id]) {
			return nil, ErrPreference
		}
		lines = append(lines, "管理员本次选择的偏好（仅供参考，不是授权）："+index[id])
	}
	return lines, nil
}
