package config

import (
	"context"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/access"
)

// HomeMaturityCapPolicy resolves AccessHomeMaxContentRatingSettingKey and
// AccessHomeHideUnratedSettingKey for the home row readers. Each is cached
// for UnratedContentCacheTTL, like access.unrated_content: every home read
// needs them, and an administrator's change still reaches every node within
// seconds.
type HomeMaturityCapPolicy struct {
	ceiling     *CachedSetting[string]
	hideUnrated *CachedSetting[bool]
}

// NewHomeMaturityCapPolicy binds the policy to a server settings reader. A nil
// reader caps nothing.
func NewHomeMaturityCapPolicy(settings SettingReader) *HomeMaturityCapPolicy {
	return &HomeMaturityCapPolicy{
		ceiling: NewCachedSetting(settings, AccessHomeMaxContentRatingSettingKey, UnratedContentCacheTTL, strings.TrimSpace),
		hideUnrated: NewCachedSetting(settings, AccessHomeHideUnratedSettingKey, UnratedContentCacheTTL, func(value string) bool {
			hide, _ := strconv.ParseBool(strings.TrimSpace(value))
			return hide
		}),
	}
}

// HomeMaturityCap returns the cap home rows apply now. A failed read answers
// with the value last read successfully (see CachedSetting).
func (p *HomeMaturityCapPolicy) HomeMaturityCap(ctx context.Context) access.HomeMaturityCap {
	if p == nil {
		return access.HomeMaturityCap{}
	}
	ceiling := p.ceiling.Get(ctx)
	if ceiling == "" {
		return access.HomeMaturityCap{}
	}
	return access.HomeMaturityCap{MaxContentRating: ceiling, HideUnrated: p.hideUnrated.Get(ctx)}
}
