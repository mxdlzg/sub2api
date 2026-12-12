package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type previousCacheUsageRepository interface {
	PreviousCacheUsage(context.Context, *UsageLog) (*UsageLog, error)
}

// UsageCacheSample is deliberately narrower than UsageLog. The correlation
// value, user, key, IP and request identifiers stay on the server.
type UsageCacheSample struct {
	ID                     int64     `json:"id"`
	CreatedAt              time.Time `json:"created_at"`
	AccountID              int64     `json:"account_id"`
	Model                  string    `json:"model"`
	ResponseModel          *string   `json:"response_model"`
	ServiceTier            *string   `json:"service_tier"`
	ReasoningEffort        *string   `json:"reasoning_effort"`
	WebSocket              bool      `json:"websocket"`
	Compaction             bool      `json:"compaction"`
	InputTokens            int       `json:"input_tokens"`
	CacheReadTokens        int       `json:"cache_read_tokens"`
	CacheCreationTokens    int       `json:"cache_creation_tokens"`
	CacheCreation30mTokens int       `json:"cache_creation_30m_tokens"`
	CacheCreation12hTokens int       `json:"cache_creation_12h_tokens"`
}

type UsageCacheDiagnosis struct {
	Current    UsageCacheSample  `json:"current"`
	Previous   *UsageCacheSample `json:"previous"`
	HasSession bool              `json:"has_session"`
}

func usageCacheSample(u *UsageLog) UsageCacheSample {
	model := u.Model
	if u.UpstreamModel != nil && *u.UpstreamModel != "" {
		model = *u.UpstreamModel
	}
	return UsageCacheSample{
		ID:                     u.ID,
		CreatedAt:              u.CreatedAt,
		AccountID:              u.AccountID,
		Model:                  model,
		ResponseModel:          u.UpstreamResponseModel,
		ServiceTier:            u.ServiceTier,
		ReasoningEffort:        u.ReasoningEffort,
		WebSocket:              u.EffectiveRequestType() == RequestTypeWSV2,
		Compaction:             u.NativeCompactionV2,
		InputTokens:            u.InputTokens,
		CacheReadTokens:        u.CacheReadTokens,
		CacheCreationTokens:    u.CacheCreationTokens,
		CacheCreation30mTokens: u.CacheCreation30mTokens,
		CacheCreation12hTokens: u.CacheCreation12hTokens,
	}
}

func (s *UsageService) CacheDiagnosis(ctx context.Context, id int64) (*UsageCacheDiagnosis, error) {
	row, err := s.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	result := &UsageCacheDiagnosis{Current: usageCacheSample(row)}
	if row.SessionID == nil || strings.TrimSpace(*row.SessionID) == "" {
		return result, nil
	}
	result.HasSession = true
	repo, ok := s.usageRepo.(previousCacheUsageRepository)
	if !ok {
		return nil, errors.New("usage repository does not support session history")
	}
	previous, err := repo.PreviousCacheUsage(ctx, row)
	if errors.Is(err, ErrUsageLogNotFound) {
		return result, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load previous cache usage: %w", err)
	}
	sample := usageCacheSample(previous)
	result.Previous = &sample
	return result, nil
}
