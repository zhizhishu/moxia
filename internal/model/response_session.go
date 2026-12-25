package model

import "time"

// ResponseSessionOwnerMatches is the single pure ownership predicate shared by
// the in-memory/DB session lookups (relay) and persistent transcript reads (op).
// A record with no owner identity (legacy 0/0 rows) is never unrestricted:
// ownership is fail-closed, and every owned record must match BOTH the API key
// and user ids. Legacy rows are not claimed or upgraded implicitly.
func ResponseSessionOwnerMatches(ownerTokenID, ownerUserID, reqTokenID, reqUserID int) bool {
	if ownerTokenID == 0 && ownerUserID == 0 {
		return false
	}
	return ownerTokenID == reqTokenID && ownerUserID == reqUserID
}

// ResponseSession stores the owner of an OpenAI Responses response id.
// The raw response id is never persisted; ResponseIDHash is sha256(response_id).
//
// OwnerTokenID / OwnerUserID pin the tenant that created the response id so a
// cross-tenant request that presents someone else's previous_response_id can be
// rejected (fail-closed) instead of being routed to the owner's channel and
// replaying the owner's history. Legacy rows written before this column existed
// carry 0/0 and are NOT unrestricted: they fail closed and are never claimed.
//
// RootHash is sha256 of the conversation root response id (stable across every
// turn of the same responses conversation) so an upstream prompt cache can be
// keyed to the conversation rather than to a per-turn message hash.
//
// Source marks how the session id was minted:
//   - "responses" (or empty/legacy): a real OpenAI Responses id that may be
//     forwarded as previous_response_id to a stateful responses upstream
//   - "chat": a local id from /v1/chat/completions — never a real Responses
//     store id; the next turn must rebuild from TranscriptJSON instead
type ResponseSession struct {
	ResponseIDHash string `json:"response_id_hash" gorm:"primaryKey;size:64"`
	ChannelID      int    `json:"channel_id" gorm:"index;not null"`
	ChannelKeyID   int    `json:"channel_key_id" gorm:"index;not null"`
	// CredentialGeneration pins the selected key's credential generation. Legacy rows
	// written before migration 050 carry 0 (unknown) and retire on generation mismatch.
	CredentialGeneration int       `json:"credential_generation" gorm:"not null;default:0"`
	OwnerTokenID         int       `json:"owner_token_id" gorm:"index;not null;default:0"`
	OwnerUserID          int       `json:"owner_user_id" gorm:"index;not null;default:0"`
	RootHash             string    `json:"root_hash" gorm:"size:64;not null;default:''"`
	Source               string    `json:"source" gorm:"size:16;not null;default:''"`
	TranscriptJSON       string    `json:"-" gorm:"type:text"`
	ToolsJSON            string    `json:"-" gorm:"type:text"`
	ExpiresAt            time.Time `json:"expires_at" gorm:"index;not null"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}
