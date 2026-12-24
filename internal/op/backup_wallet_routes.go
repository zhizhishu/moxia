package op

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// IDs in a live job select real tokens/channels. A legacy incremental insert
// must not attach the job to a target credential that only shares its ID.
func missingOnBoth(exists bool, err error) bool {
	return !exists && errors.Is(err, gorm.ErrRecordNotFound)
}

func checkWalletRoutes(tx *gorm.DB, dump *model.DBDump) error {
	tokens := map[int]model.APIKey{}
	keys := map[int]model.ChannelKey{}
	channels := map[int]model.Channel{}
	for _, k := range dump.APIKeys {
		tokens[k.ID] = k
	}
	for _, k := range dump.ChannelKeys {
		keys[k.ID] = k
	}
	for _, c := range dump.Channels {
		channels[c.ID] = c
	}
	for _, job := range dump.Wallet.Jobs {
		if id := job.OwnerTokenID; id > 0 {
			src, exists := tokens[id]
			var dst model.APIKey
			err := tx.First(&dst, id).Error
			if !missingOnBoth(exists, err) &&
				(err != nil || !exists || dst.UserID != src.UserID || dst.APIKey != src.APIKey || dst.Enabled != src.Enabled) {
				return fmt.Errorf("batch owner token conflicts with recovery snapshot")
			}
		}
		if id := job.ChannelID; id > 0 {
			src, exists := channels[id]
			var dst model.Channel
			err := tx.First(&dst, id).Error
			if !missingOnBoth(exists, err) &&
				(err != nil || !exists || dst.Name != src.Name || dst.Type != src.Type || dst.Enabled != src.Enabled || !reflect.DeepEqual(src.BaseUrls, dst.BaseUrls)) {
				return fmt.Errorf("batch channel conflicts with recovery snapshot")
			}
		}
		if id := job.ChannelKeyID; id > 0 {
			src, exists := keys[id]
			var dst model.ChannelKey
			err := tx.First(&dst, id).Error
			if !missingOnBoth(exists, err) &&
				(err != nil || !exists || dst.ChannelID != src.ChannelID || dst.ChannelKey != src.ChannelKey || dst.Enabled != src.Enabled) {
				return fmt.Errorf("batch outbound credential conflicts with recovery snapshot")
			}
		}
	}
	return nil
}
