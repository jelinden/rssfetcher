package handler

import (
	"errors"
	"fmt"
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
		Clients: []domain.ClickCount{
			{Label: "OpenAI", Count: 7},
			{Label: "Chrome", Count: 20},
			{Label: "Safari", Count: 11},
		},
		ClientBlocked: map[string]int64{"OpenAI": 3},
		Unknown:       []domain.ClickCount{{Label: "WeirdBrowser/1.0", Count: 2}},
		TopIPs: []domain.ClickCount{
			{Label: "203.0.113.7", Count: 120},
			{Label: "198.51.100.9", Count: 40},
		},
		BlockedIPs: []string{"198.51.100.9"},
		BotTotal:   7,
		HumanTotal: 33, Daily: []domain.ClickCount{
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
		// The client split, the per-client table and the unrecognised list.
		"from bots",
		"OpenAI",
		"Chrome",
		"blocked",
		"Unrecognised user agents",
		"WeirdBrowser/1.0",
		// The top-IP table and its block / unblock controls.
		"Top client IPs",
		"203.0.113.7",
		"unblock",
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
	// Bars advance left to right and stay inside the side margins.
	for i := 1; i < len(bars); i++ {
		if bars[i].X <= bars[i-1].X {
			t.Errorf("bar %d x (%d) does not advance past bar %d (%d)", i, bars[i].X, i-1, bars[i-1].X)
		}
	}
	if bars[0].X < chartMargin {
		t.Errorf("first bar x = %d, before the left margin %d", bars[0].X, chartMargin)
	}
	last := bars[len(bars)-1]
	if last.X+last.Width > chartViewW-chartMargin {
		t.Errorf("last bar right edge = %d, past the right margin", last.X+last.Width)
	}
	// The label is centred under its bar.
	if d := bars[1].LabelX - (bars[1].X + bars[1].Width/2); d < -1 || d > 1 {
		t.Errorf("label centre %d is not under the bar centre %d", bars[1].LabelX, bars[1].X+bars[1].Width/2)
	}
	// Four wide slots fit a label under every bar.
	for i, bar := range bars {
		if !bar.ShowLabel {
			t.Errorf("bar %d (%s) should show its label in a 4-day chart", i, bar.Label)
		}
	}
}

// A long range has narrow slots, so labels are thinned out rather than
// overlapping.
func TestBuildChartThinsLabels(t *testing.T) {
	daily := make([]domain.ClickCount, 90)
	for i := range daily {
		daily[i] = domain.ClickCount{Label: fmt.Sprintf("d%02d", i), Count: int64(i)}
	}
	bars, _ := buildChart(daily)
	shown := 0
	for _, bar := range bars {
		if bar.ShowLabel {
			shown++
		}
	}
	if shown >= len(bars) {
		t.Errorf("90-day chart shows a label under every bar (%d), want thinned", shown)
	}
	if shown == 0 {
		t.Error("90-day chart shows no labels at all")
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

func TestClassifyUserAgentRoute(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	rec := c.post("/analytics/classify", map[string]string{
		"userAgent": "WeirdBrowser/1.0",
		"name":      "MyBrowser",
		"isBot":     "false",
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 back to the analytics page", rec.Code)
	}
	if len(store.savedRules) != 1 {
		t.Fatalf("saved rules = %+v, want exactly one", store.savedRules)
	}
	rule := store.savedRules[0]
	if rule.Pattern != "WeirdBrowser/1.0" || rule.Name != "MyBrowser" || rule.IsBot {
		t.Errorf("saved rule = %+v, want the posted UA / name / browser verdict", rule)
	}
}

func TestClassifyUserAgentBotVerdict(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	c.post("/analytics/classify", map[string]string{
		"userAgent": "MysteryCrawler/2.0",
		"name":      "Mystery",
		"isBot":     "true",
	})
	if len(store.savedRules) != 1 || !store.savedRules[0].IsBot {
		t.Errorf("saved rules = %+v, want one marked as a bot", store.savedRules)
	}
}

func TestClassifyUserAgentRequiresAuth(t *testing.T) {
	store := newFakeStore()
	c := newClient(t, testHandler(t, store))
	// Pick up a pre-auth CSRF token and cookie first, so the request gets past
	// the CSRF middleware and actually reaches the auth check.
	c.get("/login/")

	rec := c.post("/analytics/classify", map[string]string{
		"userAgent": "x/1.0", "name": "y", "isBot": "true",
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want a redirect to login", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "/login/") {
		t.Errorf("Location = %q, want the login page", loc)
	}
	if len(store.savedRules) != 0 {
		t.Errorf("saved rules = %+v, want none", store.savedRules)
	}
}

func TestClassifyUserAgentNeedsName(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	rec := c.post("/analytics/classify", map[string]string{
		"userAgent": "x/1.0", "name": "  ", "isBot": "true",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 when the name is blank", rec.Code)
	}
	if len(store.savedRules) != 0 {
		t.Errorf("saved rules = %+v, want none", store.savedRules)
	}
}

func TestBlockAndUnblockIP(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	if rec := c.post("/analytics/block", map[string]string{"ip": "203.0.113.7"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("block status = %d, want 303", rec.Code)
	}
	if len(store.blockedIPs) != 1 || store.blockedIPs[0] != "203.0.113.7" {
		t.Errorf("blockedIPs = %+v, want the posted ip", store.blockedIPs)
	}

	if rec := c.post("/analytics/unblock", map[string]string{"ip": "203.0.113.7"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("unblock status = %d, want 303", rec.Code)
	}
	if len(store.blockedIPs) != 0 {
		t.Errorf("blockedIPs = %+v, want empty after unblock", store.blockedIPs)
	}
}

func TestBlockIPRequiresAuth(t *testing.T) {
	store := newFakeStore()
	c := newClient(t, testHandler(t, store))
	c.get("/login/") // pre-auth csrf token so the request reaches the auth check

	if rec := c.post("/analytics/block", map[string]string{"ip": "203.0.113.7"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want a redirect to login", rec.Code)
	}
	if len(store.blockedIPs) != 0 {
		t.Errorf("blockedIPs = %+v, want none", store.blockedIPs)
	}
}

func TestBlockIPNeedsIP(t *testing.T) {
	store := newFakeStore()
	c := authenticatedClient(t, store)

	if rec := c.post("/analytics/block", map[string]string{"ip": "   "}); rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for a blank ip", rec.Code)
	}
	if len(store.blockedIPs) != 0 {
		t.Errorf("blockedIPs = %+v, want none", store.blockedIPs)
	}
}
