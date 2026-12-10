package jellycompat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/config"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// seriesEpisodeSource is an episodeListSource that returns a fixed episode set
// per series via ListBySeriesIDs (the only method the series watch-state rollup
// uses). Other methods are unused by this path.
type seriesEpisodeSource struct {
	bySeries  map[string][]*models.Episode
	listCalls int
}

func (s *seriesEpisodeSource) ListBySeason(context.Context, string, int) ([]*models.Episode, error) {
	return nil, nil
}

func (s *seriesEpisodeSource) ListBySeriesGroupedBySeason(context.Context, string) (map[int][]*models.Episode, error) {
	return nil, nil
}

func (s *seriesEpisodeSource) ListBySeriesIDs(_ context.Context, ids []string) (map[string][]*models.Episode, error) {
	s.listCalls++
	out := make(map[string][]*models.Episode, len(ids))
	for _, id := range ids {
		if eps, ok := s.bySeries[id]; ok {
			out[id] = eps
		}
	}
	return out, nil
}

func (s *seriesEpisodeSource) GetByIDs(context.Context, []string) ([]*models.Episode, error) {
	return nil, nil
}

// completedProgressStoreProvider hands back a fixed completedProgressStore.
type completedProgressStoreProvider struct {
	store userstore.UserStore
}

func (p *completedProgressStoreProvider) ForUser(context.Context, int) (userstore.UserStore, error) {
	return p.store, nil
}

func (p *completedProgressStoreProvider) Close() error { return nil }

// TestLatestLimitZeroQueriesNothing: Latest has no total to report, so
// Limit=0 answers an empty array without browsing (the stub's BrowseItems
// panics).
func TestLatestLimitZeroQueriesNothing(t *testing.T) {
	h := NewItemsHandler(&stubContentService{}, nil, NewResourceIDCodec(), &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/Items/Latest?Limit=0&IsPlayed=false&EnableTotalRecordCount=true", nil)
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, &Session{Token: "token", ProfileID: "profile-1", StreamAppUserID: 1}))
	rec := httptest.NewRecorder()
	h.HandleLatest(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("Limit=0 Latest = %d %q, want 200 []", rec.Code, rec.Body.String())
	}
}

type fixedHomeMaturityCap access.HomeMaturityCap

func (c fixedHomeMaturityCap) HomeMaturityCap(context.Context) access.HomeMaturityCap {
	return access.HomeMaturityCap(c)
}

// TestLatestBrowseAppliesHomeMaturityCap: clients build their home rails from
// Latest, so its BrowseItems fallback applies the server's home maturity cap.
// A browse that is not a Latest read, such as /Items, stays uncapped.
func TestLatestBrowseAppliesHomeMaturityCap(t *testing.T) {
	browse := &stubBrowseSource{}
	svc := newDirectContentServiceForTest(browse, nil)
	svc.folderRepo = &stubFolderSource{}
	h := NewItemsHandler(svc, nil, NewResourceIDCodec(), &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h.homeMaturityCap = fixedHomeMaturityCap{MaxContentRating: "PG-13", HideUnrated: true}
	session := &Session{Token: "token", ProfileID: "profile-1", StreamAppUserID: 1}

	req := httptest.NewRequest(http.MethodGet, "/Items/Latest?Limit=10", nil)
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, session))
	rec := httptest.NewRecorder()
	h.HandleLatest(rec, req)
	if rec.Code != http.StatusOK || len(browse.calls) != 1 {
		t.Fatalf("Latest = %d with %d browse calls, want 200 with 1", rec.Code, len(browse.calls))
	}
	if got := browse.calls[0].filters.MaturityLimits; got.MaxContentRating != "PG-13" || got.AllowUnratedContent {
		t.Fatalf("Latest browse limits = %+v, want PG-13 with unrated hidden", got)
	}

	if _, err := svc.BrowseItems(t.Context(), session, url.Values{"limit": {"10"}}); err != nil {
		t.Fatal(err)
	}
	if got := browse.calls[1].filters.MaturityLimits; got.Active() {
		t.Fatalf("plain browse limits = %+v, want none", got)
	}
}
