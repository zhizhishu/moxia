package requestaudit

// joinModerationsURL 把 moderations 端点接到渠道 base_url 上。拼装规则与 decisions
// 完全一致（见 auditEndpointURL）：根 / /v1 / 尾斜杠 / 完整端点都不重复追加，
// 前缀与 query 保留；错误不回显 base_url。
func joinModerationsURL(baseURL string) (string, error) {
	return auditEndpointURL(baseURL, "/v1/moderations")
}
