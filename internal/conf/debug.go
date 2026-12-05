package conf

// IsDebug 报告是否以调试模式启动：MOXIA_DEBUG=true（口径见 env.go，旧前缀
// OCTOPUS_ 不再读取）。值必须正好是 "true"，与改造前逐字一致。
func IsDebug() bool {
	return Env("DEBUG") == "true"
}
