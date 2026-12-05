package conf

const (
	// APP_NAME is the product/env prefix of this fork (Moxia), and the only deploy-time
	// env prefix: every env read goes through Env/LookupEnv/EnvOr, which read
	// MOXIA_<SUFFIX> and nothing else (see env.go). API keys and the JWT issuer are
	// derived from it, so auth is moxia-only (sk-moxia-) — nothing may be created with,
	// or accepted from, the pre-rename name.
	APP_NAME   = "moxia"
	BRAND_NAME = APP_NAME
	APP_DESC   = "all ai service in one place"
)
