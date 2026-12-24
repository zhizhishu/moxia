package model

// RelayLogBodyChunk 按内容 SHA-256 去重存储 >= 32 KiB 日志正文分块（raw 或 zstd）。
// 单块上限 48 KiB（< 65535 B），天然兼容 SQLite BLOB、MySQL BLOB 与 PostgreSQL bytea。
type RelayLogBodyChunk struct {
	Hash       string `json:"hash" gorm:"primaryKey;size:64"`
	Encoding   int    `json:"encoding" gorm:"not null;default:0"` // 0=raw, 1=zstd
	RawSize    int    `json:"raw_size" gorm:"not null;default:0"`
	StoredSize int    `json:"stored_size" gorm:"not null;default:0"`
	Data       []byte `json:"-" gorm:"type:blob;not null"`
	CreatedAt  int64  `json:"created_at" gorm:"not null;default:0;index"`
}

func (RelayLogBodyChunk) TableName() string { return "relay_log_body_chunks" }

// RelayLogBodyRef 记录某条日志引用了哪些去重块（每对 (log_id, hash) 唯一一行，不含位置；
// 块顺序保存在 relay_logs 列内的紧凑清单字符串里，读取零额外 JOIN，删除与 GC 走索引）。
type RelayLogBodyRef struct {
	ID    int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	LogID int64  `json:"log_id" gorm:"not null;index;uniqueIndex:idx_relay_log_body_ref_pair,priority:1"`
	Hash  string `json:"hash" gorm:"size:64;not null;index;uniqueIndex:idx_relay_log_body_ref_pair,priority:2"`
}

func (RelayLogBodyRef) TableName() string { return "relay_log_body_refs" }

// RelayLogBodyWork is a durable hint, never authorization to delete or rewrite.
// A fresh database and an upgraded one both start with an empty hint index.
type RelayLogBodyWork struct {
	Kind    string `gorm:"primaryKey;size:12"`
	WorkKey string `gorm:"primaryKey;size:64"`
}

type RelayLogBodyCursor struct {
	Kind    string `gorm:"primaryKey;size:12"`
	AfterPK string `gorm:"size:64;not null"`
	HighPK  string `gorm:"size:64;not null"`
}
