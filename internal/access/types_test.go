package access

import (
	"encoding/json"
	"testing"
)

// The JSON of a Scope is hashed into access fingerprints (event-socket tickets,
// progress bootstrap snapshots). Moving the maturity fields into the embedded
// MaturityLimits must not change that JSON for a scope without an advisory-age
// limit, or a deploy would invalidate every in-flight fingerprint at once.
func TestScopeJSONKeepsMaturityKeysFlat(t *testing.T) {
	encoded, err := json.Marshal(Scope{UserID: 1, MaturityLimits: MaturityLimits{MaxContentRating: "PG", AllowUnratedContent: true}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["MaxContentRating"] != "PG" || fields["AllowUnratedContent"] != true {
		t.Fatalf("maturity fields are not flattened: %s", encoded)
	}
	for _, key := range []string{"MaturityLimits", "MaxAdvisoryAge"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("scope without an advisory limit encodes %q: %s", key, encoded)
		}
	}

	limited, err := json.Marshal(Scope{UserID: 1, MaturityLimits: MaturityLimits{MaxAdvisoryAge: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if string(limited) == string(mustMarshal(t, Scope{UserID: 1})) {
		t.Fatal("an advisory-age limit must change the scope JSON")
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestHidesUnadvised pins the one place the strict flag is read: it needs a
// limit to mean anything, so a stored flag on a profile with no limit hides
// nothing.
func TestHidesUnadvised(t *testing.T) {
	for _, tt := range []struct {
		limits MaturityLimits
		want   bool
	}{
		{MaturityLimits{}, false},
		{MaturityLimits{MaxAdvisoryAge: 10}, false},
		{MaturityLimits{RequireAdvisoryAge: true}, false},
		{MaturityLimits{MaxAdvisoryAge: 10, RequireAdvisoryAge: true}, true},
	} {
		if got := tt.limits.HidesUnadvised(); got != tt.want {
			t.Errorf("%+v.HidesUnadvised() = %v, want %v", tt.limits, got, tt.want)
		}
	}
	// Active is unchanged by the flag alone: it tightens a limit, it is not one.
	if (MaturityLimits{RequireAdvisoryAge: true}).Active() {
		t.Error("a require flag with no limit must not make the limits active")
	}
}

// TestHomeMaturityCapOnlyNarrows: the home cap combines with a profile's own
// limits without ever widening them, and admits an unrated title only when
// both the profile and the cap would.
func TestHomeMaturityCapOnlyNarrows(t *testing.T) {
	cases := []struct {
		name         string
		homeCap      HomeMaturityCap
		limits       MaturityLimits
		wantCeiling  string
		wantUnrated  bool
		wantAdvisory int
	}{
		{name: "no cap leaves the limits alone", limits: MaturityLimits{MaxContentRating: "R", AllowedTitleIDs: []string{"a"}}, wantCeiling: "R"},
		{name: "unlimited profile takes the cap and its unrated titles", homeCap: HomeMaturityCap{MaxContentRating: "PG-13"}, wantCeiling: "PG-13", wantUnrated: true},
		{name: "unlimited profile with unrated hidden", homeCap: HomeMaturityCap{MaxContentRating: "PG-13", HideUnrated: true}, wantCeiling: "PG-13"},
		{name: "looser profile ceiling is lowered", homeCap: HomeMaturityCap{MaxContentRating: "TV-14"}, limits: MaturityLimits{MaxContentRating: "R", AllowUnratedContent: true}, wantCeiling: "TV-14", wantUnrated: true},
		{name: "stricter profile ceiling stays", homeCap: HomeMaturityCap{MaxContentRating: "PG-13"}, limits: MaturityLimits{MaxContentRating: "PG", MaxAdvisoryAge: 10}, wantCeiling: "PG", wantAdvisory: 10},
		{name: "server hiding unrated from a ceilinged profile is kept", homeCap: HomeMaturityCap{MaxContentRating: "PG-13"}, limits: MaturityLimits{MaxContentRating: "R"}, wantCeiling: "PG-13"},
	}
	for _, tc := range cases {
		got := tc.homeCap.Apply(tc.limits)
		if got.MaxContentRating != tc.wantCeiling || got.AllowUnratedContent != tc.wantUnrated || got.MaxAdvisoryAge != tc.wantAdvisory {
			t.Errorf("%s: Apply = %+v, want ceiling %q unrated %v advisory %d", tc.name, got, tc.wantCeiling, tc.wantUnrated, tc.wantAdvisory)
		}
		if tc.homeCap.Active() && got.AllowedTitleIDs != nil {
			t.Errorf("%s: allowed titles %v survive the cap", tc.name, got.AllowedTitleIDs)
		}
	}
}
