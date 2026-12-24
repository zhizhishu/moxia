package batchimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// Encode every input before opening the wallet transaction.
func (s *Service) submitFunded(ctx context.Context, input SubmitInput, settings Settings, selection *Selection) (*model.BatchImageJob, error) {
	if err := validateBuildable(input); err != nil {
		return nil, err
	}
	hold := settings.UnitPrice * float64(countOutputs(input.Items, input.Task))
	requestJSON, err := json.Marshal(map[string]any{
		"task": input.Task, "model": input.Model, "response_mime_type": input.ResponseMimeType,
		"aspect_ratio": input.AspectRatio, "image_size": input.ImageSize,
		"provider": selection.Provider, "items": redactItemsForStorage(input.Items),
	})
	if err != nil {
		return nil, fmt.Errorf("batch image: encode request: %w", err)
	}
	now := time.Now()
	job := &model.BatchImageJob{
		BatchID: op.BatchImageNewID(), Status: model.BatchImageJobStatusQueued,
		Model: selection.UpstreamModel, RequestModel: input.Model,
		ChannelID: selection.Channel.ID, ChannelKeyID: selection.ChannelKey.ID,
		Provider: selection.Provider, OwnerUserID: input.OwnerUserID, OwnerTokenID: input.OwnerTokenID,
		IdempotencyKey: strings.TrimSpace(input.IdempotencyKey), RequestHash: s.requestHash(input),
		ItemCount: len(input.Items), ResponseMimeType: input.ResponseMimeType,
		AspectRatio: input.AspectRatio, ImageSize: input.ImageSize,
		RequestJSON: string(requestJSON), HoldAmount: hold, UnitPriceSnapshot: settings.UnitPrice,
		ExpiresAt: now.Add(time.Duration(settings.RetentionHours) * time.Hour).Unix(), Metadata: input.Metadata,
	}
	items := make([]model.BatchImageItem, 0, len(input.Items))
	for index, item := range input.Items {
		referenceJSON, err := json.Marshal(item.ReferenceImages)
		if err != nil {
			return nil, fmt.Errorf("batch image: encode reference images: %w", err)
		}
		items = append(items, model.BatchImageItem{
			BatchID: job.BatchID, CustomID: strings.TrimSpace(item.CustomID),
			Status: model.BatchImageItemStatusPending, PromptPreview: previewOf(item.Prompt),
			Prompt: item.Prompt, ReferenceImagesJSON: string(referenceJSON),
			RequestHash: op.BatchImageRequestHash([]byte(item.Prompt)), SourceLineNumber: index + 1,
			ProviderSourceObj: "", ImageCount: requestedUnits(item, input.Task),
		})
	}
	if err := op.BatchImageCreateFunded(ctx, job, items); err != nil {
		// An ambiguous commit must never trigger another debit. Read the stable
		// batch identity first; a concurrent idempotency winner may have another ID.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		stored, lookupErr := op.BatchImageGetForOwner(check, job.BatchID, job.OwnerUserID, job.OwnerTokenID)
		if lookupErr != nil {
			return nil, fmt.Errorf("batch %s admission could not be reconciled: %w", job.BatchID, errors.Join(err, lookupErr))
		}
		if stored == nil && job.IdempotencyKey != "" {
			stored, lookupErr = op.BatchImageGetByIdempotencyKey(check, job.OwnerUserID, job.OwnerTokenID, job.IdempotencyKey)
		}
		if lookupErr != nil {
			return nil, lookupErr
		}
		if stored != nil {
			if stored.BatchID == job.BatchID && (stored.ChargeReceipt == nil || *stored.ChargeReceipt != "batch:"+job.BatchID+":charge") {
				return nil, err
			}
			if stored.RequestHash != job.RequestHash {
				return nil, ErrIdempotencyConflict
			}
			return stored, nil
		}
		return nil, err
	}
	return job, nil
}
