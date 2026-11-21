package jellycompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/sections"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

type fakeHubSectionLister []*sections.PageSection

func (l fakeHubSectionLister) ListByScope(context.Context, string, *int) ([]*sections.PageSection, error) {
	return l, nil
}

// hubOverrideStore answers a profile's section overrides.
type hubOverrideStore struct {
	userstore.UserStore
	overrides []userstore.SectionOverride
}

func (s *hubOverrideStore) ListSectionOverrides(context.Context, string, string, string) ([]userstore.SectionOverride, error) {
	return s.overrides, nil
}

// TestHubSectionViewsFollowHome: a Home row becomes a view only when the
// profile sees it on Home in an app. A row the profile hid, one naming only a
// library the viewer cannot see, and a web-only hero banner must not appear,
// even by ID, and a non-collection row never does.
func TestHubSectionViewsFollowHome(t *testing.T) {
	h := NewItemsHandler(&stubContentService{}, nil, NewResourceIDCodec(), &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil,
		func(context.Context, int, string) catalog.AccessFilter {
			return catalog.AccessFilter{AllowedLibraryIDs: []int{1}}
		}, nil)
	h.sectionLister = fakeHubSectionLister{
		{ID: "100", SectionType: sections.SectionCustomFilter, Title: "Web Hero", Featured: true, WebOnly: true, Position: 0, Config: json.RawMessage(`{"filter_type":"movie"}`)},
		{ID: "101", SectionType: sections.SectionCustomFilter, Title: "Visible Movies", Position: 1, Config: json.RawMessage(`{"filter_type":"movie"}`)},
		{ID: "102", SectionType: sections.SectionCollection, Title: "Hidden By Profile", Position: 2, Config: json.RawMessage(`{"library_collection_id":"c1"}`)},
		{ID: "103", SectionType: sections.SectionCustomFilter, Title: "Other Library", Position: 3, Config: json.RawMessage(`{"filter_type":"movie","filter_library_id":99}`)},
		{ID: "104", SectionType: sections.SectionRecentlyAdded, Title: "Recently Added", Position: 4, Config: json.RawMessage(`{}`)},
	}
	h.storeProvider = &completedProgressStoreProvider{store: &hubOverrideStore{
		overrides: []userstore.SectionOverride{{SectionID: "102", Hidden: true}},
	}}
	session := &Session{Token: "token", ProfileID: "profile-1", StreamAppUserID: 1}

	views := h.hubSectionViews(context.Background(), session)
	if len(views) != 1 || views[0].Name != "Visible Movies" || views[0].CollectionType != "movies" {
		t.Fatalf("hub views = %v, want only Visible Movies (movies)", dtoNames(views))
	}

	router := chi.NewRouter()
	router.Get("/Items/{id}", h.HandleItem)
	router.Get("/Items", h.HandleItems)
	serve := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, session))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	encode := func(id string) string { return h.codec.EncodeStringID(EncodedIDSection, id) }

	if rec := serve("/Items/" + encode("101")); rec.Code != http.StatusOK {
		t.Fatalf("GET visible view = %d %s, want 200", rec.Code, rec.Body.String())
	}
	for _, id := range []string{"100", "102", "103", "104"} {
		if rec := serve("/Items/" + encode(id)); rec.Code != http.StatusNotFound {
			t.Errorf("GET view %s = %d, want 404", id, rec.Code)
		}
	}

	rec := serve("/Items?ParentId=" + encode("101") + "&SortBy=Random&Recursive=true")
	var page queryResultDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Items) != 0 || page.TotalRecordCount != 0 {
		t.Fatalf("browse view = %d %s, want an empty page", rec.Code, rec.Body.String())
	}
}

// TestHubSectionLatestDB: a view's Latest rail is the row's items, with
// HidePlayedInLatest's IsPlayed=false applied before the client's Limit so a
// watched title never shortens the rail.
func TestHubSectionLatestDB(t *testing.T) {
	f := newLatestParityFixture(t, 6, 0, 0) // movie 1 is watched
	f.handler.sectionsFetcher = sections.NewFetcher(f.pool)
	cfg, err := json.Marshal(catalog.QueryDefinition{MediaScope: "movie", LibraryIDs: []int{f.movieLib}, Match: "all", Groups: []catalog.QueryGroup{}})
	if err != nil {
		t.Fatal(err)
	}
	sectionID := strconv.FormatInt(time.Now().UnixNano(), 10)
	f.handler.sectionLister = fakeHubSectionLister{
		{ID: sectionID, SectionType: sections.SectionCustomFilter, Title: "Picks", ItemLimit: 100, Config: cfg},
	}
	viewID := f.handler.codec.EncodeStringID(EncodedIDSection, sectionID)

	q := url.Values{"ParentId": {viewID}, "Limit": {"5"}, "IsPlayed": {"false"}}
	req := httptest.NewRequest(http.MethodGet, "/Items/Latest?"+q.Encode(), nil)
	req = req.WithContext(context.WithValue(req.Context(), compatSessionKey, f.session))
	body, _, _ := f.serveLatest(t, req)
	var items []baseItemDTO
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	watched := f.handler.codec.EncodeStringID(EncodedIDItem, f.movies[1])
	if len(items) != 5 || slices.ContainsFunc(items, func(dto baseItemDTO) bool { return dto.ID == watched || dto.ParentID != viewID }) {
		t.Fatalf("rail = %v, want the 5 unwatched movies parented to the view", dtoNames(items))
	}
}
