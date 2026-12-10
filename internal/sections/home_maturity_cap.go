package sections

import (
	"context"
	"strings"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/catalog"
)

type homeMaturityCapKey struct{}

// WithHomeMaturityCap marks ctx as a read of page rows (the home screen's,
// or a library page's) under the server's home maturity cap
// (access.HomeMaturityCap). Every row FetchOne and FetchAll fetch under ctx
// then applies it, except the viewer's own rows (see HomeMaturityCapExempt).
// Only page row reads install it: the library grid, Explore all, search and
// item reads never do, so the cap cannot hide a title anywhere else. An
// inactive cap leaves ctx unchanged.
func WithHomeMaturityCap(ctx context.Context, homeCap access.HomeMaturityCap) context.Context {
	if !homeCap.Active() {
		return ctx
	}
	return context.WithValue(ctx, homeMaturityCapKey{}, homeCap)
}

// HomeMaturityCapFrom returns the home maturity cap WithHomeMaturityCap put
// on ctx, and whether there is one. A home read that does not go through
// FetchOne (the Jellyfin Latest fallback browse) applies it itself.
func HomeMaturityCapFrom(ctx context.Context) (access.HomeMaturityCap, bool) {
	homeCap, ok := ctx.Value(homeMaturityCapKey{}).(access.HomeMaturityCap)
	return homeCap, ok && homeCap.Active()
}

// HomeMaturityCapExempt reports whether a page row lists the viewer's own
// titles rather than discovery picks, so the home maturity cap leaves it
// alone: what the profile is watching, has queued, or collected itself.
// Every other row, recommendations and household activity included, is
// capped.
func HomeMaturityCapExempt(s ResolvedSection) bool {
	switch s.SectionType {
	case SectionContinueWatching, SectionNextUp, SectionNextInSeries, SectionReturningShows,
		SectionWatchlist, SectionFavorites:
		return true
	case SectionCollection:
		return strings.TrimSpace(ParseCollectionConfig(s.Config).UserCollectionID) != ""
	default:
		return false
	}
}

// applyHomeMaturityCap folds the home maturity cap on ctx into filter for a
// row the cap covers. The narrowed maturity limits are part of every
// access-scoped cache key (catalog.AccessFilter.WriteAccessScopeCacheKey), so
// a capped row never shares a cached list with an uncapped read of the same
// row.
func applyHomeMaturityCap(ctx context.Context, s ResolvedSection, filter catalog.AccessFilter) catalog.AccessFilter {
	homeCap, ok := HomeMaturityCapFrom(ctx)
	if !ok || HomeMaturityCapExempt(s) {
		return filter
	}
	filter.MaturityLimits = homeCap.Apply(filter.MaturityLimits)
	return filter
}
