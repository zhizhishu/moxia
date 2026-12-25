package op

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ResponseSessionTranscript struct {
	Messages []transformerModel.Message `json:"messages"`
	Tools    []transformerModel.Tool    `json:"tools,omitempty"`
}

func ResponseSessionIDHash(responseID string) string {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(responseID))
	return hex.EncodeToString(sum[:])
}

// ResponseSessionBind is the backward-compatible entry point (no owner identity /
// conversation root). Prefer ResponseSessionBindOwned so the tenant that created
// the response id is recorded for cross-tenant isolation.
func ResponseSessionBind(ctx context.Context, responseID string, channelID, channelKeyID int, ttl time.Duration) error {
	return ResponseSessionBindOwned(ctx, responseID, channelID, channelKeyID, 0, 0, "", "", ttl)
}

func ResponseSessionBindOwned(ctx context.Context, responseID string, channelID, channelKeyID, ownerTokenID, ownerUserID int, rootHash, source string, ttl time.Duration) error {
	return ResponseSessionBindOwnedGeneration(ctx, responseID, channelID, channelKeyID, 0, ownerTokenID, ownerUserID, rootHash, source, ttl)
}

func ResponseSessionBindOwnedGeneration(ctx context.Context, responseID string, channelID, channelKeyID, credentialGeneration, ownerTokenID, ownerUserID int, rootHash, source string, ttl time.Duration) error {
	responseIDHash := ResponseSessionIDHash(responseID)
	if responseIDHash == "" || channelID == 0 || channelKeyID == 0 {
		return nil
	}
	if ttl <= 0 {
		return nil
	}
	conn := db.GetDB()
	if conn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	source = strings.TrimSpace(source)
	row := model.ResponseSession{
		ResponseIDHash:       responseIDHash,
		ChannelID:            channelID,
		ChannelKeyID:         channelKeyID,
		CredentialGeneration: credentialGeneration,
		OwnerTokenID:         ownerTokenID,
		OwnerUserID:          ownerUserID,
		RootHash:             rootHash,
		Source:               source,
		ExpiresAt:            now.Add(ttl),
	}
	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		// Qualify existing columns for PostgreSQL. MySQL evaluates assignments
		// left-to-right, so decide both transcript fields before changing owner.
		column := func(name string) clause.Column { return clause.Column{Table: clause.CurrentTable, Name: name} }
		keep := func(name string) clause.Expr {
			return gorm.Expr("CASE WHEN ? = ? AND ? = ? AND ? = ? THEN ? ELSE '' END",
				column("owner_token_id"), row.OwnerTokenID,
				column("owner_user_id"), row.OwnerUserID,
				column("credential_generation"), row.CredentialGeneration,
				column(name))
		}
		updates := clause.Set{
			{Column: clause.Column{Name: "transcript_json"}, Value: keep("transcript_json")},
			{Column: clause.Column{Name: "tools_json"}, Value: keep("tools_json")},
		}
		updates = append(updates, clause.Assignments(map[string]any{
			"channel_id": row.ChannelID, "channel_key_id": row.ChannelKeyID,
			"credential_generation": row.CredentialGeneration,
			"owner_token_id":        row.OwnerTokenID, "owner_user_id": row.OwnerUserID,
			"root_hash": row.RootHash, "source": row.Source,
			"expires_at": row.ExpiresAt, "updated_at": now,
		})...)
		return conn.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "response_id_hash"}}, DoUpdates: updates,
		}).Create(&row).Error
	})
}

func ResponseSessionOwner(ctx context.Context, responseID string) (model.ResponseSession, bool, error) {
	responseIDHash := ResponseSessionIDHash(responseID)
	if responseIDHash == "" {
		return model.ResponseSession{}, false, nil
	}
	conn := db.GetReadDB()
	if conn == nil {
		return model.ResponseSession{}, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	var row model.ResponseSession
	err := conn.WithContext(ctx).
		Where("response_id_hash = ? AND expires_at > ?", responseIDHash, now).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.ResponseSession{}, false, nil
	}
	if err != nil {
		return model.ResponseSession{}, false, err
	}
	if row.ChannelID == 0 || row.ChannelKeyID == 0 {
		return model.ResponseSession{}, false, nil
	}
	return row, true, nil
}

func ResponseSessionBindTranscript(
	ctx context.Context,
	responseID string,
	messages []transformerModel.Message,
	tools []transformerModel.Tool,
	ownerTokenID, ownerUserID int,
	ttl time.Duration,
) error {
	return ResponseSessionBindTranscriptOwnedGeneration(ctx, responseID, messages, tools, ownerTokenID, ownerUserID, 0, ttl)
}

func ResponseSessionBindTranscriptOwnedGeneration(
	ctx context.Context,
	responseID string,
	messages []transformerModel.Message,
	tools []transformerModel.Tool,
	ownerTokenID, ownerUserID, credentialGeneration int,
	ttl time.Duration,
) error {
	responseIDHash := ResponseSessionIDHash(responseID)
	if responseIDHash == "" || len(messages) == 0 || ttl <= 0 {
		return nil
	}
	conn := db.GetDB()
	if conn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	transcriptBytes, err := json.Marshal(messages)
	if err != nil {
		return err
	}
	toolsBytes, err := json.Marshal(tools)
	if err != nil {
		return err
	}
	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.
			Model(&model.ResponseSession{}).
			Where("response_id_hash = ? AND owner_token_id = ? AND owner_user_id = ? AND credential_generation = ?", responseIDHash, ownerTokenID, ownerUserID, credentialGeneration).
			Updates(map[string]any{
				"transcript_json": string(transcriptBytes),
				"tools_json":      string(toolsBytes),
				"expires_at":      time.Now().Add(ttl),
			}).Error
	})
}

func ResponseSessionTranscriptOwned(
	ctx context.Context,
	responseID string,
	ownerTokenID, ownerUserID int,
) (ResponseSessionTranscript, bool, error) {
	transcript, _, ok, err := ResponseSessionTranscriptOwnedGeneration(ctx, responseID, ownerTokenID, ownerUserID)
	return transcript, ok, err
}

func ResponseSessionTranscriptOwnedGeneration(
	ctx context.Context,
	responseID string,
	ownerTokenID, ownerUserID int,
) (ResponseSessionTranscript, int, bool, error) {
	row, ok, err := ResponseSessionOwner(ctx, responseID)
	if err != nil || !ok {
		return ResponseSessionTranscript{}, 0, false, err
	}
	// Fail-closed via the shared pure matcher: legacy owner-less rows (0/0) are
	// never unrestricted and are not claimed; every owned row must match both key
	// and user, so a key transferred to another user loses the old session.
	ownerMatches := model.ResponseSessionOwnerMatches(row.OwnerTokenID, row.OwnerUserID, ownerTokenID, ownerUserID)
	if !ownerMatches || strings.TrimSpace(row.TranscriptJSON) == "" {
		return ResponseSessionTranscript{}, row.CredentialGeneration, false, nil
	}
	var transcript ResponseSessionTranscript
	if err := json.Unmarshal([]byte(row.TranscriptJSON), &transcript.Messages); err != nil {
		return ResponseSessionTranscript{}, row.CredentialGeneration, false, err
	}
	if strings.TrimSpace(row.ToolsJSON) != "" {
		if err := json.Unmarshal([]byte(row.ToolsJSON), &transcript.Tools); err != nil {
			return ResponseSessionTranscript{}, row.CredentialGeneration, false, err
		}
	}
	return transcript, row.CredentialGeneration, len(transcript.Messages) > 0, nil
}

// ResponseSessionPruneExpired deletes response-session bindings past their TTL. Driven by a
// periodic task (see task.Init) instead of inline on the bind path, where the DELETE stalled
// whichever request happened to cross the throttle window and — worse — its error was
// swallowed, so a permanently failing prune (locked DB) grew the table invisibly.
// ResponseSessionOwner already filters expired rows on read, so read correctness never
// depended on this running promptly.
func ResponseSessionPruneExpired(ctx context.Context) error {
	conn := db.GetDB()
	if conn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.Where("expires_at <= ?", time.Now()).Delete(&model.ResponseSession{}).Error
	})
}
