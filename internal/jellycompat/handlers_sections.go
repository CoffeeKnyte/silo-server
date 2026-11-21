package jellycompat

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/sections"
)

// Home hub section views.
//
// The collection and custom-filter rows an admin puts on Home appear to
// Jellyfin clients (Infuse, the Jellyfin apps) as CollectionFolder views next
// to the real libraries, so a client that builds its home screen from
// "Latest in <library>" rails shows each row as a rail:
//
//   - /UserViews lists one view per row the profile sees on Home.
//   - GET /Items/{id} answers the view, as clients fetch it before browsing.
//   - /Items/Latest?ParentId={view} serves the row's items.
//   - /Items?ParentId={view} answers an empty page on purpose. Rich clients
//     hydrate every library with about a dozen browse queries (random,
//     recently added, one per genre), and serving those from a row fetch made
//     the views dominate home-screen load. A row is only a rail.
//
// Every read degrades to an empty answer, never an error, when sections are
// not wired or a fetch fails.

// hubSectionScope is the page whose rows become views.
const hubSectionScope = "home"

// hubSectionLister lists a page's enabled admin rows
// (*sections.Repository).
type hubSectionLister interface {
	ListByScope(ctx context.Context, scope string, libraryID *int) ([]*sections.PageSection, error)
}

// isSectionViewID reports whether raw names a hub section view.
func isSectionViewID(codec *ResourceIDCodec, raw string) bool {
	id, err := codec.DecodeStringID(EncodedIDSection, raw)
	return err == nil && id != ""
}

// hubSections returns the admin's Home rows the session sees that become
// views, in Home order. It applies the same pipeline as native Home
// (sections.VisibleSections, then ForClient for an app), so a row the profile
// hid, one naming only libraries the viewer cannot see, or a web-only hero
// banner never becomes a view. Native Home falls back to the default rows when
// an admin configured none; those hold no collection or custom-filter row,
// so this reads the configured rows only.
func (h *ItemsHandler) hubSections(ctx context.Context, session *Session) []sections.ResolvedSection {
	if h.sectionLister == nil || session == nil {
		return nil
	}
	admin, err := h.sectionLister.ListByScope(ctx, hubSectionScope, nil)
	if err != nil {
		slog.WarnContext(ctx, "jellycompat: listing hub sections failed", "component", "jellycompat", "error", err)
		return nil
	}
	overrides, err := h.hubSectionOverrides(ctx, session)
	if err != nil {
		// Fail closed, as native Home does: without the profile's overrides a
		// row it hid would come back.
		slog.WarnContext(ctx, "jellycompat: loading hub section overrides failed", "component", "jellycompat", "error", err)
		return nil
	}
	visible := sections.ForClient(sections.VisibleSections(admin, overrides, h.resolveAccessFilter(ctx, session)), false)
	return slices.DeleteFunc(visible, func(s sections.ResolvedSection) bool {
		// A row the profile built itself has a UUID ID, which the codec maps
		// back only on the node that encoded it, so its view would break
		// after a restart or on another node. Admin rows have numeric IDs,
		// which encode statelessly.
		if s.IsCustom {
			return true
		}
		_, ok := hubSectionCollectionType(s)
		return !ok
	})
}

// hubSectionOverrides loads the session profile's Home row overrides.
func (h *ItemsHandler) hubSectionOverrides(ctx context.Context, session *Session) ([]sections.ProfileSectionOverride, error) {
	if h.storeProvider == nil || session.ProfileID == "" {
		return nil, nil
	}
	store, err := h.storeProvider.ForUser(ctx, session.StreamAppUserID)
	if err != nil {
		return nil, err
	}
	stored, err := store.ListSectionOverrides(ctx, session.ProfileID, hubSectionScope, "")
	if err != nil {
		return nil, err
	}
	return sections.ProfileOverridesFromStore(stored), nil
}

// findHubSection returns the visible row sectionID names.
func (h *ItemsHandler) findHubSection(ctx context.Context, session *Session, sectionID string) (sections.ResolvedSection, bool) {
	for _, s := range h.hubSections(ctx, session) {
		if s.ID == sectionID {
			return s, true
		}
	}
	return sections.ResolvedSection{}, false
}

// hubSectionCollectionType is the Jellyfin collection type of a row's view:
// that of a library holding the row's configured media scope. ok is false
// for a row that does not become a view. Only collection and custom-filter
// rows do (Continue Watching, recommendations and the like are per-profile
// feeds, not libraries), and not book rows, whose libraries the compat
// surface leaves out.
func hubSectionCollectionType(s sections.ResolvedSection) (collectionType string, ok bool) {
	if s.SectionType != sections.SectionCollection && s.SectionType != sections.SectionCustomFilter {
		return "", false
	}
	switch sections.ParseConfigFilters(s.Config).MediaScope {
	case compatMovieType:
		return libraryCollectionType("movies"), true
	case compatSeriesType, compatEpisodeType:
		return libraryCollectionType("series"), true
	case "", catalog.MediaScopeVideo, catalog.MediaScopeVideoWithEpisodes:
		return libraryCollectionType("mixed"), true
	default:
		return "", false
	}
}

// hubSectionViews maps the session's hub sections to CollectionFolder views.
func (h *ItemsHandler) hubSectionViews(ctx context.Context, session *Session) []baseItemDTO {
	rows := h.hubSections(ctx, session)
	views := make([]baseItemDTO, 0, len(rows))
	for _, s := range rows {
		views = append(views, h.hubSectionView(s))
	}
	return views
}

// viewMediaType is the MediaType Jellyfin gives a library view.
const viewMediaType = "Unknown"

// hubSectionView builds a row's CollectionFolder, shaped like the synthetic
// Collections view. It carries no artwork.
func (h *ItemsHandler) hubSectionView(s sections.ResolvedSection) baseItemDTO {
	id := h.codec.EncodeStringID(EncodedIDSection, s.ID)
	collectionType, _ := hubSectionCollectionType(s)
	return baseItemDTO{
		ID:                   id,
		Type:                 itemTypeCollectionFolder,
		CollectionType:       collectionType,
		MediaType:            viewMediaType,
		IsFolder:             true,
		Name:                 s.Title,
		ServerID:             h.mapper.serverID,
		SortName:             strings.ToLower(s.Title),
		DisplayPreferencesID: displayPreferencesID(id),
		ImageTags:            map[string]string{},
		UserData: &itemUserDataDTO{
			Key:    id,
			ItemID: id,
		},
	}
}

// handleHubSectionItem serves GET /Items/{id} for a hub section view.
func (h *ItemsHandler) handleHubSectionItem(w http.ResponseWriter, r *http.Request, session *Session, sectionID string) {
	s, ok := h.findHubSection(r.Context(), session, sectionID)
	if !ok {
		writeError(w, http.StatusNotFound, "NotFound", "Item not found")
		return
	}
	writeJSON(w, http.StatusOK, h.hubSectionView(s))
}

// handleHubSectionLatest serves GET /Items/Latest?ParentId={view}: the row's
// items as a bare array, with Latest's played, item-type and rating filters
// and response options applied.
func (h *ItemsHandler) handleHubSectionLatest(w http.ResponseWriter, r *http.Request, session *Session, query itemsQuery) {
	items := h.hubSectionLatest(r.Context(), session, query)
	h.applyListFileFields(r.Context(), session, items, query)
	applyItemsResponseOptions(items, query)
	writeJSON(w, http.StatusOK, items)
}

// hubSectionLatest builds a row's Latest rail, as loadLatestViaSections does
// for a library: the row is fetched through the shared section fetch with a
// fixed budget, so the client's Limit never becomes a cache key, and the
// result is cut to the client's Limit afterwards.
func (h *ItemsHandler) hubSectionLatest(ctx context.Context, session *Session, query itemsQuery) []baseItemDTO {
	empty := []baseItemDTO{}
	if h.sectionsFetcher == nil {
		return empty
	}
	section, ok := h.findHubSection(ctx, session, query.parentSectionID)
	if !ok {
		return empty
	}

	filter := h.resolveAccessFilter(ctx, session)
	filter.MaturityLimits = clampMaturityLimits(filter.MaturityLimits, query.maxOfficialRating)
	// The row's own size bounds the rail, as on Home, up to the Latest fetch
	// budget.
	section.ItemLimit = min(section.ItemLimit, compatLatestCacheFetchLimit)
	withItems, err := h.sectionsFetcher.FetchOne(ctx, section, nil, filter.AllowedLibraryIDs, session.StreamAppUserID, session.ProfileID, filter)
	if err != nil {
		sections.LogFetchError(ctx, "jellycompat", section, err)
		return empty
	}

	// The fetched items may be the shared cached list: filter a copy.
	candidates := slices.DeleteFunc(slices.Clone(withItems.Items), func(mi *models.MediaItem) bool {
		return mi == nil || !query.allowsItemType(mi.Type)
	})
	limit := query.limit
	if limit <= 0 {
		limit = compatDefaultBrowseLimit
	}
	if query.isPlayed == nil && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	listItems := h.compatListItemsFromModels(ctx, filter, candidates)
	// A series has no progress row of its own; roll its watch state up from
	// its episodes so Played and UnplayedItemCount are right.
	h.content.EnrichSeriesUserData(ctx, session, listItems)
	if query.isPlayed != nil {
		listItems, err = h.filterListItemsByPlayed(ctx, session, listItems, *query.isPlayed)
		if err != nil {
			slog.WarnContext(ctx, "jellycompat: hub section played filter failed", "component", "jellycompat", "section_id", section.ID, "error", err)
			return empty
		}
		if len(listItems) > limit {
			listItems = listItems[:limit]
		}
	}

	items, err := h.buildLatestItemDTOs(ctx, session, query, listItems)
	if err != nil {
		slog.WarnContext(ctx, "jellycompat: hub section latest failed", "component", "jellycompat", "section_id", section.ID, "error", err)
		return empty
	}
	// buildLatestItemDTOs returns one DTO per list item, in order. A row can
	// hold episodes, which a library's Latest never does, so they get their
	// series artwork here.
	parentID := h.codec.EncodeStringID(EncodedIDSection, section.ID)
	seriesImages := make(map[string]seriesImageSet)
	for i := range items {
		if items[i].ParentID == "" {
			items[i].ParentID = parentID
		}
		if i < len(listItems) && strings.EqualFold(listItems[i].Type, "episode") {
			h.enrichEpisodeSeriesImages(ctx, session, &items[i], listItems[i].SeriesID, seriesImages)
		}
	}
	return items
}

// filterListItemsByPlayed keeps the items whose played state is played.
func (h *ItemsHandler) filterListItemsByPlayed(ctx context.Context, session *Session, items []upstreamListItem, played bool) ([]upstreamListItem, error) {
	progress, err := resolveProgressForContentIDs(ctx, session, h.userData, contentIDsFromListItems(items))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(item upstreamListItem) bool {
		p := progress[item.ContentID]
		isPlayed := (item.UserData != nil && item.UserData.Played) || (p != nil && p.Completed)
		return isPlayed != played
	}), nil
}
