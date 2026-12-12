package mongo

import (
	"context"
	"testing"
	"time"

	"github.com/jelinden/rssfetcher/app/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// clickEvent builds one click document for the analytics tests.
func clickEvent(itemID bson.ObjectID, title, link, source, lang, category, via string, at time.Time) domain.ClickEvent {
	return domain.ClickEvent{
		ID:       bson.NewObjectID(),
		ItemID:   itemID,
		Title:    title,
		Link:     link,
		Source:   source,
		Language: lang,
		Category: category,
		At:       at,
		Via:      via,
	}
}

func TestClickAnalytics(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	popular := bson.NewObjectID()
	other := bson.NewObjectID()

	// Every event is anchored to a fixed hour of a known day, so the counts
	// do not depend on the hour the test happens to run in. (Times later than
	// "now" are fine: the queries count them, nothing rejects the future.)
	events := []domain.ClickEvent{
		// Three server captures of the same title today.
		clickEvent(popular, "Popular", "https://example.com/1", "Yle", "fi", "Tech", "server", today.Add(9*time.Hour)),
		clickEvent(popular, "Popular", "https://example.com/1", "Yle", "fi", "Tech", "server", today.Add(8*time.Hour)),
		clickEvent(popular, "Popular", "https://example.com/1", "Yle", "fi", "Tech", "server", today.Add(7*time.Hour)),
		// Two client captures of another title: one today, one yesterday.
		clickEvent(other, "Other", "https://example.com/2", "IS", "fi", "Tech", "client", today.Add(6*time.Hour)),
		clickEvent(other, "Other", "https://example.com/2", "IS", "fi", "Koti", "client", today.AddDate(0, 0, -1).Add(10*time.Hour)),
		// One older than the 30 day range: counted in Total, nowhere else.
		clickEvent(popular, "Popular", "https://example.com/1", "Yle", "fi", "Tech", "server", today.AddDate(0, 0, -40)),
	}
	docs := make([]any, 0, len(events))
	for i := range events {
		docs = append(docs, &events[i])
	}
	if _, err := store.collection(clickCollection).InsertMany(ctx, docs); err != nil {
		t.Fatalf("inserting click events: %v", err)
	}

	got, err := store.ClickAnalytics(ctx, 30)
	if err != nil {
		t.Fatalf("ClickAnalytics: %v", err)
	}

	if got.Total != 6 {
		t.Errorf("Total = %d, want 6 (all time)", got.Total)
	}
	if got.InRange != 5 {
		t.Errorf("InRange = %d, want 5 (the 40 day old click is outside)", got.InRange)
	}
	if got.Today != 4 {
		t.Errorf("Today = %d, want 4", got.Today)
	}
	if got.Unique != 2 {
		t.Errorf("Unique = %d, want 2 (two distinct articles in the range)", got.Unique)
	}
	if got.Server != 3 || got.Client != 2 {
		t.Errorf("server/client split = %d/%d, want 3/2 (in range)", got.Server, got.Client)
	}

	if len(got.TopTitles) != 2 {
		t.Fatalf("TopTitles = %+v, want two rows", got.TopTitles)
	}
	if got.TopTitles[0].Title != "Popular" || got.TopTitles[0].Count != 3 {
		t.Errorf("top title = %+v, want Popular with 3 clicks", got.TopTitles[0])
	}
	if got.TopTitles[0].Link != "https://example.com/1" {
		t.Errorf("top title link = %q", got.TopTitles[0].Link)
	}
	if got.TopTitles[1].Title != "Other" || got.TopTitles[1].Count != 2 {
		t.Errorf("second title = %+v, want Other with 2 clicks", got.TopTitles[1])
	}

	if len(got.TopSources) != 2 || got.TopSources[0].Label != "Yle" || got.TopSources[0].Count != 3 {
		t.Errorf("TopSources = %+v, want Yle first with 3", got.TopSources)
	}
	if len(got.TopCategories) != 2 || got.TopCategories[0].Label != "Tech" || got.TopCategories[0].Count != 4 {
		t.Errorf("TopCategories = %+v, want Tech first with 4", got.TopCategories)
	}
	if len(got.Languages) != 1 || got.Languages[0].Label != "fi" || got.Languages[0].Count != 5 {
		t.Errorf("Languages = %+v, want fi with 5", got.Languages)
	}

	// The daily series covers the whole range, oldest first, with zero for
	// the days nothing was clicked.
	if len(got.Daily) != 30 {
		t.Fatalf("Daily = %d rows, want 30", len(got.Daily))
	}
	first := got.Daily[0]
	if first.Count != 0 {
		t.Errorf("oldest day = %d clicks, want 0 (the only old click is 40 days back)", first.Count)
	}
	yesterday := got.Daily[28]
	if yesterday.Count != 1 {
		t.Errorf("yesterday = %d clicks, want 1", yesterday.Count)
	}
	todaysRow := got.Daily[29]
	if todaysRow.Count != 4 {
		t.Errorf("today = %d clicks, want 4", todaysRow.Count)
	}
	if todaysRow.Label != today.Format("2006-01-02") {
		t.Errorf("today's row label = %q, want %q", todaysRow.Label, today.Format("2006-01-02"))
	}

	// The recent list is newest first.
	if len(got.Recent) != 6 {
		t.Fatalf("Recent = %d rows, want 6", len(got.Recent))
	}
	if got.Recent[0].Title != "Popular" || !got.Recent[0].At.After(got.Recent[1].At) {
		t.Errorf("recent order = %+v then %+v, want newest first", got.Recent[0], got.Recent[1])
	}
}

func TestClickAnalyticsEmptyCollection(t *testing.T) {
	store := testStore(t)

	got, err := store.ClickAnalytics(context.Background(), 7)
	if err != nil {
		t.Fatalf("ClickAnalytics: %v", err)
	}
	if got.Total != 0 || got.InRange != 0 || got.Today != 0 || got.Unique != 0 {
		t.Errorf("empty collection = %+v, want all zero", got)
	}
	if len(got.Daily) != 7 {
		t.Errorf("Daily = %d rows, want the full 7 day range", len(got.Daily))
	}
	if len(got.TopTitles) != 0 || len(got.Recent) != 0 {
		t.Error("empty collection produced rows")
	}
}

func TestClickAnalyticsClampsRange(t *testing.T) {
	store := testStore(t)

	// A hand edited ?days= must not ask for a scan of a million days.
	got, err := store.ClickAnalytics(context.Background(), 100000)
	if err != nil {
		t.Fatalf("ClickAnalytics: %v", err)
	}
	if got.Days != 365 || len(got.Daily) != 365 {
		t.Errorf("days = %d, daily = %d rows, want the 365 day clamp", got.Days, len(got.Daily))
	}

	got, err = store.ClickAnalytics(context.Background(), 0)
	if err != nil {
		t.Fatalf("ClickAnalytics: %v", err)
	}
	if got.Days != 30 {
		t.Errorf("days = %d, want the 30 day default", got.Days)
	}
}

// TestClassifyClient pins the client detection against real user agents,
// including the crawlers the site actually sees and the human browsers that
// must be told apart from them.
func TestClassifyClient(t *testing.T) {
	cases := []struct {
		ua    string
		name  string
		isBot bool
		known bool
	}{
		{"OAI-SearchBot/1.4; +https://openai.com/searchbot", "OpenAI", true, true},
		{"Bytespider; spider-feedback@bytedance.com", "ByteDance", true, true},
		{"PetalBot;+https://webmaster.petalsearch.com/site/petalbot)", "Huawei Petal", true, true},
		{"RiverBot/1.0 (+https://river.ai/bot)", "River", true, true},
		{"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "Google", true, true},
		{"SomeRandomCrawler/1.0", "", true, false}, // crawler-shaped but unnamed
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36", "Chrome", false, true},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1", "Safari", false, true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:121.0) Gecko/20100101 Firefox/121.0", "Firefox", false, true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0", "Edge", false, true},
		{"SomeTotallyUnknownThing/2.0", "", false, false}, // matched nothing
		{"", "", false, false},
	}
	for _, tc := range cases {
		name, isBot, known := classifyClient(tc.ua)
		if name != tc.name || isBot != tc.isBot || known != tc.known {
			t.Errorf("classifyClient(%q) = (%q, %v, %v), want (%q, %v, %v)", tc.ua, name, isBot, known, tc.name, tc.isBot, tc.known)
		}
	}
}

func TestSafeArticleLink(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/a": "https://example.com/a",
		"http://example.com/a":  "http://example.com/a",
		"javascript:alert(1)":   "",
		"JavaScript:alert(1)":   "",
		"data:text/html,x":      "",
		"/fi/0":                 "",
		"":                      "",
		"://broken":             "",
	} {
		if got := safeArticleLink(in); got != want {
			t.Errorf("safeArticleLink(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFillDaily(t *testing.T) {
	from := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	rows := []clickLabelCount{
		{Label: "2026-02-01", Count: 2},
		{Label: "2026-02-03", Count: 5},
	}

	got := fillDaily(rows, from, 4)
	if len(got) != 4 {
		t.Fatalf("fillDaily = %d rows, want 4", len(got))
	}
	want := []domain.ClickCount{
		{Label: "2026-02-01", Count: 2},
		{Label: "2026-02-02", Count: 0},
		{Label: "2026-02-03", Count: 5},
		{Label: "2026-02-04", Count: 0},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestMatchUserAgentRule(t *testing.T) {
	rules := []domain.UserAgentRule{
		{Pattern: "weirdbrowser", Name: "MyBrowser", IsBot: false},
		{Pattern: "", Name: "empty-pattern", IsBot: true}, // skipped, never matches
	}
	name, isBot, ok := matchUserAgentRule("Some WeirdBrowser/1.0 thing", rules)
	if !ok || name != "MyBrowser" || isBot {
		t.Errorf("match = (%q, %v, %v), want (MyBrowser, false, true)", name, isBot, ok)
	}
	if _, _, ok := matchUserAgentRule("nothing to see here", rules); ok {
		t.Error("an unmatched UA should not match any rule")
	}
}

func TestSaveAndListUserAgentRules(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	if err := store.SaveUserAgentRule(ctx, "WeirdBrowser/1.0", "MyBrowser", false); err != nil {
		t.Fatalf("save: %v", err)
	}
	rules, err := store.UserAgentRules(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rules) != 1 {
		t.Fatalf("rules = %+v, want one", rules)
	}
	if rules[0].Pattern != "WeirdBrowser/1.0" || rules[0].Name != "MyBrowser" || rules[0].IsBot {
		t.Errorf("rule = %+v, want the saved values", rules[0])
	}
	if err := store.SaveUserAgentRule(ctx, "   ", "x", true); err == nil {
		t.Error("a blank pattern should be rejected")
	}
}

func TestBlockUnblockAndTopIPs(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	today := time.Now().UTC().Format("2006-01-02")
	if _, err := store.collection(requestCountCollection).InsertMany(ctx, []any{
		bson.M{"key": "ip:203.0.113.7", "day": today, "count": 5},
		bson.M{"key": "ip:203.0.113.7", "day": today, "count": 3},
		bson.M{"key": "ip:198.51.100.9", "day": today, "count": 2},
		bson.M{"key": "bot:Bytespider/1.0", "day": today, "count": 9}, // not an ip key
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	ips, err := store.TopIPs(ctx, time.Now().UTC().AddDate(0, 0, -1))
	if err != nil {
		t.Fatalf("TopIPs: %v", err)
	}
	if len(ips) != 2 {
		t.Fatalf("TopIPs = %+v, want two ips (bot keys excluded)", ips)
	}
	if ips[0].Label != "203.0.113.7" || ips[0].Count != 8 {
		t.Errorf("top ip = %+v, want 203.0.113.7 summed to 8", ips[0])
	}

	if err := store.BlockIP(ctx, "203.0.113.7"); err != nil {
		t.Fatalf("BlockIP: %v", err)
	}
	blocked, err := store.BlockedIPs(ctx)
	if err != nil {
		t.Fatalf("BlockedIPs: %v", err)
	}
	if len(blocked) != 1 || blocked[0] != "203.0.113.7" {
		t.Errorf("blocked = %+v, want the blocked ip", blocked)
	}

	if err := store.UnblockIP(ctx, "203.0.113.7"); err != nil {
		t.Fatalf("UnblockIP: %v", err)
	}
	blocked, _ = store.BlockedIPs(ctx)
	if len(blocked) != 0 {
		t.Errorf("blocked = %+v, want empty after unblock", blocked)
	}
}

func TestClientBlocked(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	today := time.Now().UTC().Format("2006-01-02")
	if _, err := store.collection(requestCountCollection).InsertMany(ctx, []any{
		bson.M{"key": "blockedbot:Bytespider; spider-feedback@bytedance.com", "day": today, "count": 4},
		bson.M{"key": "blockedbot:Googlebot/2.1", "day": today, "count": 2},
		bson.M{"key": "blockedbot:SomeUnknownCrawler/1.0", "day": today, "count": 9}, // no client row
		bson.M{"key": "ip:203.0.113.7", "day": today, "count": 5},                    // not a blocked key
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	blocked, err := store.clientBlocked(ctx, time.Now().UTC().AddDate(0, 0, -1))
	if err != nil {
		t.Fatalf("clientBlocked: %v", err)
	}
	if blocked["ByteDance"] != 4 {
		t.Errorf("ByteDance blocked = %d, want 4", blocked["ByteDance"])
	}
	if blocked["Google"] != 2 {
		t.Errorf("Google blocked = %d, want 2", blocked["Google"])
	}
	if _, ok := blocked[""]; ok {
		t.Error("agents that classify to no name should not produce a nameless row")
	}
	if len(blocked) != 2 {
		t.Errorf("blocked = %+v, want only the two named clients", blocked)
	}
}
