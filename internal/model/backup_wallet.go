package model

// V4 recovery types are exclusively for the administrator-login backup.
// Keep their field sets explicit: a new private column requires a deliberate
// decision here. Ordinary API types retain their original JSON exclusions.

type BackupBatchImageJob struct {
	ID                int64             `json:"id"`
	BatchID           string            `json:"batch_id"`
	CreatedAt         int64             `json:"created_at"`
	UpdatedAt         int64             `json:"updated_at"`
	SubmittedAt       int64             `json:"submitted_at"`
	CompletedAt       int64             `json:"completed_at"`
	SettledAt         int64             `json:"settled_at"`
	ExpiresAt         int64             `json:"expires_at"`
	Status            string            `json:"status"`
	ProviderRawState  string            `json:"provider_raw_state"`
	Model             string            `json:"model"`
	RequestModel      string            `json:"request_model"`
	Provider          string            `json:"provider"`
	OwnerTokenID      int               `json:"owner_token_id"`
	OwnerUserID       int               `json:"owner_user_id"`
	ChannelID         int               `json:"channel_id"`
	ChannelKeyID      int               `json:"channel_key_id"`
	TaskName          string            `json:"task_name"`
	IdempotencyKey    string            `json:"idempotency_key"`
	RequestHash       string            `json:"request_hash"`
	ItemCount         int               `json:"item_count"`
	SuccessCount      int               `json:"success_count"`
	FailCount         int               `json:"fail_count"`
	CancelledCount    int               `json:"cancelled_count"`
	ResponseMimeType  string            `json:"response_mime_type"`
	AspectRatio       string            `json:"aspect_ratio"`
	ImageSize         string            `json:"image_size"`
	RequestJSON       string            `json:"request_json"`
	ProviderJobName   string            `json:"provider_job_name"`
	ProviderInputRef  string            `json:"provider_input_ref"`
	ProviderOutputRef string            `json:"provider_output_ref"`
	HoldAmount        float64           `json:"hold_amount"`
	OldHold           float64           `json:"-"`
	OldClaim          int64             `json:"-"`
	LegacyEvidence    *string           `json:"legacy_evidence,omitempty"`
	LegacyDebit       *float64          `json:"legacy_debit,omitempty"`
	LegacyPaid        *float64          `json:"legacy_paid,omitempty"`
	QuotedHold        float64           `json:"quoted_hold"`
	ActualDebit       float64           `json:"actual_debit"`
	BillingBucket     string            `json:"billing_bucket"`
	BillingWindowEnd  int64             `json:"billing_window_end"`
	RefundedAmount    float64           `json:"refunded_amount"`
	RefundOwedAmount  float64           `json:"refund_owed_amount"`
	ChargeReceipt     *string           `json:"charge_receipt"`
	SettlementReceipt *string           `json:"settlement_receipt"`
	KeyReserved       *float64          `json:"key_reserved,omitempty"`
	UnitPriceSnapshot float64           `json:"unit_price_snapshot"`
	ChargedAmount     float64           `json:"charged_amount"`
	OutputExpiresAt   int64             `json:"output_expires_at"`
	OutputDeletedAt   int64             `json:"output_deleted_at"`
	DownloadedAt      int64             `json:"downloaded_at"`
	ErrorCode         string            `json:"error_code"`
	ErrorMessage      string            `json:"error_message"`
	Metadata          map[string]string `json:"metadata"`
}

type BackupBatchImageItem struct {
	ID                  int64  `json:"id"`
	BatchID             string `json:"batch_id"`
	CustomID            string `json:"custom_id"`
	Status              string `json:"status"`
	PromptPreview       string `json:"prompt_preview"`
	Prompt              string `json:"prompt"`
	ReferenceImagesJSON string `json:"reference_images_json"`
	RequestHash         string `json:"request_hash"`
	SourceLineNumber    int    `json:"source_line_number"`
	ProviderSourceObj   string `json:"provider_source_object"`
	SourceByteOffset    int64  `json:"source_byte_offset"`
	SourceByteLength    int64  `json:"source_byte_length"`
	MimeType            string `json:"mime_type"`
	FileExtension       string `json:"file_extension"`
	ImageCount          int    `json:"image_count"`
	BillableUnits       *int   `json:"billable_units"`
	IndexedAt           int64  `json:"indexed_at"`
	ErrorCode           string `json:"error_code"`
	ErrorMessage        string `json:"error_message"`
}

type BackupUserBalanceLog struct {
	ID            int64    `json:"id"`
	UserID        int      `json:"user_id"`
	ActorID       int      `json:"actor_id"`
	ActorName     string   `json:"actor_name"`
	Mode          string   `json:"mode"`
	Delta         float64  `json:"delta"`
	BalanceBefore float64  `json:"balance_before"`
	BalanceAfter  float64  `json:"balance_after"`
	TaskID        string   `json:"task_id"`
	ReceiptID     *string  `json:"receipt_id"`
	SystemBefore  *float64 `json:"system_before"`
	SystemAfter   *float64 `json:"system_after"`
	SystemDelta   *float64 `json:"system_delta"`
	Reason        string   `json:"reason"`
	CreatedAt     int64    `json:"created_at"`
}

type BackupUserQuotaPolicy struct {
	UserID           int     `json:"user_id"`
	Enabled          bool    `json:"enabled"`
	Timezone         string  `json:"timezone"`
	AnchorAt         int64   `json:"anchor_at"`
	FiveHourCost     float64 `json:"five_hour_cost"`
	WeeklyCost       float64 `json:"weekly_cost"`
	MonthlyCost      float64 `json:"monthly_cost"`
	FiveHourRequests int64   `json:"five_hour_requests"`
	WeeklyRequests   int64   `json:"weekly_requests"`
	MonthlyRequests  int64   `json:"monthly_requests"`
	AllowedModels    string  `json:"allowed_models"`
	Revision         int64   `json:"revision"`
	Serial           int64   `json:"serial"`
	CreatedAt        int64   `json:"created_at"`
	UpdatedAt        int64   `json:"updated_at"`
}

type BackupUserQuotaWindow struct {
	UserID         int     `json:"user_id"`
	Period         string  `json:"period"`
	StartAt        int64   `json:"start_at"`
	EndAt          int64   `json:"end_at"`
	CostUsed       float64 `json:"cost_used"`
	CostReserved   float64 `json:"cost_reserved"`
	Accepted       int64   `json:"accepted"`
	FailedAccepted int64   `json:"failed_accepted"`
}

type BackupUserQuotaReceipt struct {
	SourceKey      string  `json:"source_key"`
	UserID         int     `json:"user_id"`
	SourceKind     string  `json:"source_kind"`
	RequestModel   string  `json:"request_model"`
	PolicyRevision int64   `json:"policy_revision"`
	AcceptedAt     int64   `json:"accepted_at"`
	Units          int64   `json:"units"`
	FiveHourStart  int64   `json:"five_hour_start"`
	WeekStart      int64   `json:"week_start"`
	MonthStart     int64   `json:"month_start"`
	Cost           float64 `json:"cost"`
	Reserved       float64 `json:"reserved"`
	FailedUnits    int64   `json:"failed_units"`
	Outcome        string  `json:"outcome"`
	SettledAt      int64   `json:"settled_at"`
}

// These are part of wallet recovery even when optional analytics are omitted.
type BackupBatchKey struct {
	APIKeyID int     `json:"api_key_id"`
	Reserved float64 `json:"reserved"`
	Cost     float64 `json:"cost"`
}

type WalletBackup struct {
	BatchKeys []BackupBatchKey         `json:"batch_keys,omitempty"`
	Jobs      []BackupBatchImageJob    `json:"jobs"`
	Items     []BackupBatchImageItem   `json:"items"`
	Ledger    []BackupUserBalanceLog   `json:"ledger"`
	Policies  []BackupUserQuotaPolicy  `json:"policies"`
	Windows   []BackupUserQuotaWindow  `json:"windows"`
	Receipts  []BackupUserQuotaReceipt `json:"receipts"`
}
