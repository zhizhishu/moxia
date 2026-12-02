package setting

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// CreateFingerprintProfile returns the post-create profile, including defaults
// and the assigned ID. Shared profile persistence/cache remain owned by op.
func CreateFingerprintProfile(ctx context.Context, profile model.FingerprintProfile) (model.FingerprintProfile, error) {
	if err := op.FingerprintProfileCreate(&profile, ctx); err != nil {
		return model.FingerprintProfile{}, err
	}
	return profile, nil
}
