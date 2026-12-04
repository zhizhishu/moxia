package modeltest

import (
	"github.com/zhizhishu/moxia/internal/fingerprint"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

type resolvedFingerprint = fingerprint.Resolved

func resolveFingerprint(channel *dbmodel.Channel) resolvedFingerprint {
	return fingerprint.Resolve(channel)
}
