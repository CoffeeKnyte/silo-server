package sections

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/catalog"
)

// TestHomeMaturityCapSparesOwnRows: a capped page read (home or library)
// narrows discovery rows, keys them apart from uncapped reads of the same row, and leaves the
// viewer's own rows and every read without the cap alone.
func TestHomeMaturityCapSparesOwnRows(t *testing.T) {
	homeCap := access.HomeMaturityCap{MaxContentRating: "PG-13", HideUnrated: true}
	capped := WithHomeMaturityCap(t.Context(), homeCap)
	filter := catalog.AccessFilter{AllowedLibraryIDs: []int{1}}

	trending := ResolvedSection{SectionType: SectionTrendingOnServer, ItemLimit: 20}
	got := applyHomeMaturityCap(capped, trending, filter)
	if got.MaxContentRating != "PG-13" || got.AllowUnratedContent {
		t.Fatalf("capped trending row limits = %+v, want PG-13 with unrated hidden", got.MaturityLimits)
	}
	if resolvedListCacheKey(trending, nil, []int{1}, got) == resolvedListCacheKey(trending, nil, []int{1}, filter) {
		t.Fatal("capped and uncapped trending rows share a resolved-list cache key")
	}
	// A library page row keys its library too, and still apart when capped.
	random := ResolvedSection{SectionType: SectionRandom, ItemLimit: 20}
	libraryID := 3
	if resolvedListCacheKey(random, &libraryID, nil, applyHomeMaturityCap(capped, random, filter)) == resolvedListCacheKey(random, &libraryID, nil, filter) {
		t.Fatal("capped and uncapped library random rows share a resolved-list cache key")
	}
	if got := applyHomeMaturityCap(t.Context(), trending, filter); got.Active() {
		t.Fatalf("read without the cap was narrowed to %+v", got.MaturityLimits)
	}

	own := []ResolvedSection{
		{SectionType: SectionContinueWatching},
		{SectionType: SectionNextUp},
		{SectionType: SectionWatchlist},
		{SectionType: SectionFavorites},
		{SectionType: SectionCollection, Config: json.RawMessage(`{"user_collection_id":"uc1"}`)},
	}
	for _, s := range own {
		if got := applyHomeMaturityCap(capped, s, filter); got.Active() {
			t.Errorf("own row %s %s was capped to %+v", s.SectionType, strings.TrimSpace(string(s.Config)), got.MaturityLimits)
		}
	}
	library := ResolvedSection{SectionType: SectionCollection, Config: json.RawMessage(`{"library_collection_id":"c1"}`)}
	if got := applyHomeMaturityCap(capped, library, filter); got.MaxContentRating != "PG-13" {
		t.Errorf("library collection row limits = %+v, want the cap", got.MaturityLimits)
	}
}
