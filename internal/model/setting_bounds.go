package model

// 数值设置的上界常量。它们与 setting.go 的默认值/校验同属一组口径，只是换个文件放：
// model/setting.go 已经有 1284 行的既有行数帽（internal/archguard/baselines_test.go），
// 这些常量的字与语义一个字没改，单纯搬家，免得给帽加码（与 moxia_brand_env.go 同规矩）。

// MaxUpstreamHeaderTimeoutSeconds bounds the configurable per-attempt header wait. It
// exists so the seconds value can never overflow into a negative time.Duration (which
// the relay would read as "disabled"); one day is far beyond any healthy slow upstream.
const MaxUpstreamHeaderTimeoutSeconds = 86400

// MaxRelayRequestTotalTimeoutSeconds bounds relay_request_total_timeout_seconds (24h).
// Only a guard against overflow-into-negative when a raw DB write bypasses Validate;
// the shipped default is far below it.
const MaxRelayRequestTotalTimeoutSeconds = 86400

// MaxRelayNoBreakerRetryBudgetSeconds bounds the automatic rescue window for routes that
// contain DisableCircuitBreaker channels. It is shared by the API validation here and the
// relay reader (intervention.NoBreakerRetryBudget) so the two can never drift apart, and
// it is also the hard ceiling on the unified automatic-recovery window: 300s measured
// from the first rescuable failure, whatever branch the request takes.
const MaxRelayNoBreakerRetryBudgetSeconds = 300
