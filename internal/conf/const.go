package conf

const (
	// APP_NAME is the product/env prefix of this fork (Moxia). Deployments that still
	// export OCTOPUS_* keep working: every env read goes through Env/LookupEnv, which
	// falls back to LEGACY_APP_NAME (see env.go). API keys and the JWT issuer are
	// derived from it, so both move to the moxia names — stored sk-octopus-* keys are
	// accepted only while the legacy_octopus_key_compat setting is on.
	APP_NAME = "moxia"
	// LEGACY_APP_NAME is the previous product name. It is the fallback env prefix and
	// the prefix of API keys minted by older builds. Nothing new may be created with it.
	LEGACY_APP_NAME = "octopus"
	BRAND_NAME      = APP_NAME
	APP_DESC        = "all ai service in one place"
)
