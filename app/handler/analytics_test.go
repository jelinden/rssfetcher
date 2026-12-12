package handler

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jelinden/rssfetcher/app/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// sampleAnalytics is a canned ClickAnalytics result, shaped like what the
// mongo store returns, so the page can be rendered without a database.
func sampleAnalytics() domain.ClickAnalytics {
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	return domain.ClickAnalytics{
		Days:    30,
		From:    now.AddDate(0, 0, -29),
		Total:   120,
		InRange: 40,
		Today:   3,
		Unique:  12,
		Server:  35,
		Client:  5,
		TopTitles: []domain.ClickedItem{
			{
				ItemID: bson.NewObjectID(),
				Title:  "Sample title",
				Link:   "https://example.com/a",
				Source: "Example",
				Count:  9,
			},
		},
		TopSources:    []domain.ClickCount{{Label: "Example", Count: 20}},
		TopCategories: []domain.ClickCount{{Label: "Tech", Count: 15}},
		Languages:     []domain.ClickCount{{Label: "en", Count: 40}},
		Daily: []domain.ClickCount{
			{Label: yesterday, Count: 5},
			{Label: today, Count: 3},
		},
		Recent: []domain.ClickEvent{
			{
				ItemID: bson.NewObjectID(),
				Title:  "Recent click",
				Link:   "https://example.com/b",
				Source: "Example",
				At:     now,
				Via:    "server",
				Page:   "/fi/0",
				IP:     "192.0.2.1",
			},
		},
	}
}

func TestAnalyticsHandlerRenders(t *testing.T) {
	store := newFakeStore()
	store.analytics = sampleAnalytics()
	c := authenticatedClient(t, store)

	rec := c.get("/analytics/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Click analytics",
		// The summary cards and the grouped tables.
		"clicks all time",
		"Sample title",
		"Example",
		"Tech",
		// The recent clicks list, with the visitor details.
		"Recent click",
		"192.0.2.1",
		"/fi/0",
		// The daily chart is plain SVG: the UI runs no JavaScript.
		"<svg",
		"<rect",
		// The range selector.
		`href="/analytics/?days=7"`,
		`href="/analytics/?days=90"`,
		// The nav carries the link on every page.
		`href="/analytics/"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q", want)
		}
	}
	// One bar per day of the range.
	if n := strings.Count(body, "<rect"); n != 2 {
		t.Errorf("%d chart bars rendered, want one per day (2)", n)
	}
}

func TestAnalyticsHandlerEmptyState(t *testing.T) {
	store := newFakeStore()
	// The zero ClickAnalytics: no clicks at all.
	c := authenticatedClient(t, store)

	rec := c.get("/analytics/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"No clicks recorded yet.", "Nothing clicked in this range."} {
		if !strings.Contains(body, want) {
			t.Errorf("empty state does not contain %q", want)
		}
	}
	if strings.Contains(body, "<rect") {
		t.Error("an empty range still drew chart bars")
	}
}

func TestAnalyticsHandlerRequiresAuth(t *testing.T) {
	store := newFakeStore()
	c := newClient(t, testHandler(t, store))

	rec := c.get("/analytics/")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (redirect to login)", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/login/") {
		t.Errorf("Location = %q, want the login page", loc)
	}
}

func TestAnalyticsHandlerRangeParameter(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"", 30},
		{"?days=7", 7},
		{"?days=30", 30},
		{"?days=90", 90},
		// Anything the selector does not offer is the default, not an error.
		{"?days=abc", 30},
		{"?days=99999", 30},
		{"?days=-7", 30},
	} {
		c.get("/analytics/" + tc.query)
		if store.analyticsDays != tc.want {
			t.Errorf("/analytics/%s reached the store as %d days, want %d", tc.query, store.analyticsDays, tc.want)
		}
	}
}

func TestAnalyticsHandlerReportsStoreErrors(t *testing.T) {
	store := newFakeStore()
	store.analyticsErr = errors.New("boom")
	c := authenticatedClient(t, store)

	rec := c.get("/analytics/")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Error("internal error details leaked to the client")
	}
}

func TestBuildChart(t *testing.T) {
	daily := []domain.ClickCount{
		{Label: "2026-01-01", Count: 0},
		{Label: "2026-01-02", Count: 1000},
		{Label: "2026-01-03", Count: 500},
		// A single click against a maximum of a thousand has no share of the
		// plot area once integer division is done; it still gets a bar.
		{Label: "2026-01-04", Count: 1},
	}
	bars, max := buildChart(daily)

	if max != 1000 {
		t.Errorf("max = %d, want 1000", max)
	}
	if len(bars) != len(daily) {
		t.Fatalf("bars = %d, want %d", len(bars), len(daily))
	}
	// The busiest day fills the plot area.
	if bars[1].Height != chartPlotH || bars[1].Y != 0 {
		t.Errorf("busiest bar = height %d at y %d, want %d at 0", bars[1].Height, bars[1].Y, chartPlotH)
	}
	// Half of the maximum is half the plot area.
	if bars[2].Height != chartPlotH/2 {
		t.Errorf("half-count bar height = %d, want %d", bars[2].Height, chartPlotH/2)
	}
	// A click that gets no share of the maximum still gets a visible bar.
	if bars[3].Height != 1 {
		t.Errorf("smallest bar height = %d, want 1", bars[3].Height)
	}
	// A day without clicks has no bar at all.
	if bars[0].Height != 0 || bars[0].Y != chartPlotH {
		t.Errorf("empty day = height %d at y %d, want 0 at %d", bars[0].Height, bars[0].Y, chartPlotH)
	}
	// Bars advance by the slot width, and the labels carry the days.
	if bars[2].X != 2*chartSlot+2 {
		t.Errorf("bar x = %d, want %d", bars[2].X, 2*chartSlot+2)
	}
	if bars[2].Label != "2026-01-03" {
		t.Errorf("bar label = %q", bars[2].Label)
	}
}

func TestBuildChartEmpty(t *testing.T) {
	bars, max := buildChart(nil)
	if len(bars) != 0 || max != 0 {
		t.Errorf("empty daily = %d bars, max %d", len(bars), max)
	}
}

func TestParseDays(t *testing.T) {
	for raw, want := range map[string]int{
		"7":   7,
		"30":  30,
		"90":  90,
		"":    30,
		"abc": 30,
		"1":   30,
		"365": 30,
	} {
		if got := parseDays(raw); got != want {
			t.Errorf("parseDays(%q) = %d, want %d", raw, got, want)
		}
	}
}
