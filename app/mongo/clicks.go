package mongo

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jelinden/rssfetcher/app/domain"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// recentClicksLimit is how many of the newest clicks the analytics page lists.
const recentClicksLimit = 50

// ClickAnalytics aggregates the click events newsfeedreader records into what
// the analytics page renders. days bounds the range - the counts in it, the top
// lists and the daily chart; Total is always the all-time count. days outside
// 1..365 is clamped, so a hand-edited URL cannot ask for a million day scan.
func (s *Store) ClickAnalytics(ctx context.Context, days int) (domain.ClickAnalytics, error) {
	if days <= 0 {
		days = 30
	}
	if days > 365 {
		days = 365
	}

	// The range is a whole number of UTC days ending today, so the daily chart
	// has exactly `days` buckets and "today" means today, wherever the server
	// happens to live.
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	from := today.AddDate(0, 0, -(days - 1))

	out := domain.ClickAnalytics{Days: days, From: from}
	col := s.collection(clickCollection)
	inRange := bson.M{"at": bson.M{"$gte": from}}

	var err error
	if out.Total, err = s.countClicks(ctx, col, bson.M{}); err != nil {
		return out, err
	}
	if out.InRange, err = s.countClicks(ctx, col, inRange); err != nil {
		return out, err
	}
	if out.Today, err = s.countClicks(ctx, col, bson.M{"at": bson.M{"$gte": today}}); err != nil {
		return out, err
	}

	facet, err := s.clickFacet(ctx, col, inRange)
	if err != nil {
		return out, err
	}
	if len(facet.Unique) > 0 {
		out.Unique = facet.Unique[0].N
	}
	for _, row := range facet.Via {
		switch row.Label {
		case "server":
			out.Server = row.Count
		case "client":
			out.Client = row.Count
		}
	}
	for _, row := range facet.Titles {
		out.TopTitles = append(out.TopTitles, domain.ClickedItem{
			ItemID: row.ItemID,
			Title:  row.Title,
			// The link goes to a publisher's page and ends up as an href in
			// the admin UI; a feed that stored something exotic there must
			// not be able to turn it into a javascript: URL.
			Link:   safeArticleLink(row.Link),
			Source: row.Source,
			Count:  row.Count,
		})
	}
	out.TopSources = labelCounts(facet.Sources, 10)
	out.TopCategories = labelCounts(facet.Categories, 10)
	out.Languages = labelCounts(facet.Languages, 10)
	out.Daily = fillDaily(facet.Daily, from, days)

	out.Recent, err = s.recentClicks(ctx, col)
	if err != nil {
		return out, err
	}

	rules, err := s.UserAgentRules(ctx)
	if err != nil {
		return out, err
	}
	clients, unknown, botTotal, err := s.clientTraffic(ctx, col, inRange, rules)
	if err != nil {
		return out, err
	}
	out.Clients = clients
	out.Unknown = unknown
	out.BotTotal = botTotal
	out.HumanTotal = out.InRange - botTotal

	out.TopIPs, err = s.TopIPs(ctx, from)
	if err != nil {
		return out, err
	}
	out.ClientBlocked, err = s.clientBlocked(ctx, from)
	if err != nil {
		return out, err
	}
	out.BlockedIPs, err = s.BlockedIPs(ctx)
	if err != nil {
		return out, err
	}
	return out, nil
}

// clientBlocked sums the refused-request counters ("blockedbot:<agent>",
// written by newsfeedreader when it turns a crawler away) by the client name
// the agent classifies to, so the traffic table can show how many requests
// each client was refused. Agents that classify to no name are dropped: they
// have no row in the table to attach to.
func (s *Store) clientBlocked(ctx context.Context, from time.Time) (map[string]int64, error) {
	fromDay := from.Format("2006-01-02")

	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := s.collection(requestCountCollection).Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"key": bson.M{"$regex": "^blockedbot:"},
			"day": bson.M{"$gte": fromDay},
		}}},
		{{Key: "$group", Value: bson.M{"_id": "$key", "count": bson.M{"$sum": "$count"}}}},
	})
	if err != nil {
		return nil, fmt.Errorf("mongo: aggregate blocked requests: %w", err)
	}
	defer cursor.Close(ctx)

	var rows []clickLabelCount
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("mongo: decode blocked requests: %w", err)
	}
	out := map[string]int64{}
	for _, row := range rows {
		name, _, _ := classifyClient(strings.TrimPrefix(row.Label, "blockedbot:"))
		if name != "" {
			out[name] += row.Count
		}
	}
	return out, nil
}

// TopIPs returns the busiest client addresses in the range, summed from the
// per-IP request counters newsfeedreader records. The keys are stored as
// "ip:<addr>"; the prefix is stripped here so the table shows bare addresses.
func (s *Store) TopIPs(ctx context.Context, from time.Time) ([]domain.ClickCount, error) {
	fromDay := from.Format("2006-01-02")

	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := s.collection(requestCountCollection).Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"key": bson.M{"$regex": "^ip:"},
			"day": bson.M{"$gte": fromDay},
		}}},
		{{Key: "$group", Value: bson.M{
			"_id":   bson.M{"$substrBytes": bson.A{"$key", 3, 64}},
			"count": bson.M{"$sum": "$count"},
		}}},
		{{Key: "$sort", Value: bson.M{"count": -1}}},
		{{Key: "$limit", Value: 30}},
	})
	if err != nil {
		return nil, fmt.Errorf("mongo: aggregate top ips: %w", err)
	}
	defer cursor.Close(ctx)

	var rows []clickLabelCount
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("mongo: decode top ips: %w", err)
	}
	out := make([]domain.ClickCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, domain.ClickCount{Label: row.Label, Count: row.Count})
	}
	return out, nil
}

// BlockedIPs lists the addresses currently blocked from the site.
func (s *Store) BlockedIPs(ctx context.Context) ([]string, error) {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := s.collection(blockedIPCollection).Find(ctx, bson.M{})
	if err != nil {
		return nil, fmt.Errorf("mongo: list blocked ips: %w", err)
	}
	defer cursor.Close(ctx)

	var docs []struct {
		IP string `bson:"ip"`
	}
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("mongo: decode blocked ips: %w", err)
	}
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.IP)
	}
	sort.Strings(out)
	return out, nil
}

// BlockIP adds an address to the block list; newsfeedreader answers every
// request from it with the limit page.
func (s *Store) BlockIP(ctx context.Context, ip string) error {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return fmt.Errorf("mongo: an ip is required")
	}

	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	_, err := s.collection(blockedIPCollection).UpdateOne(ctx,
		bson.M{"ip": ip},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "blockedAt", Value: time.Now().UTC()}}},
			{Key: "$setOnInsert", Value: bson.D{{Key: "ip", Value: ip}}},
		},
		options.UpdateOne().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("mongo: block ip %s: %w", ip, err)
	}
	return nil
}

// UnblockIP removes an address from the block list.
func (s *Store) UnblockIP(ctx context.Context, ip string) error {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	if _, err := s.collection(blockedIPCollection).DeleteOne(ctx, bson.M{"ip": strings.TrimSpace(ip)}); err != nil {
		return fmt.Errorf("mongo: unblock ip %s: %w", ip, err)
	}
	return nil
}

// userAgentCount is one (user agent, count) row of the bot aggregation.
type userAgentCount struct {
	UserAgent string `bson:"_id"`
	Count     int64  `bson:"count"`
}

// clientTraffic groups the range's clicks by user agent and sorts each agent
// into the client tables: named crawlers and named human browsers are summed
// by name, while anything unrecognised is kept as its raw user agent so the
// page can list it for inspection. It returns the per-client counts (most
// first), the unrecognised user agents (most first) and the total bot clicks.
// Grouping by agent server-side keeps this bounded by the number of distinct
// agents, not by the number of clicks.
func (s *Store) clientTraffic(ctx context.Context, col *mongo.Collection, inRange bson.M, rules []domain.UserAgentRule) (clients []domain.ClickCount, unknown []domain.ClickCount, botTotal int64, err error) {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := col.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: inRange}},
		{{Key: "$group", Value: bson.M{"_id": "$userAgent", "count": bson.M{"$sum": 1}}}},
		{{Key: "$sort", Value: bson.M{"count": -1}}},
	})
	if err != nil {
		return nil, nil, 0, fmt.Errorf("mongo: aggregate clicks by user agent: %w", err)
	}
	defer cursor.Close(ctx)

	var rows []userAgentCount
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, nil, 0, fmt.Errorf("mongo: decode user agent aggregates: %w", err)
	}

	perClient := map[string]int64{}
	for _, row := range rows {
		name, isBot, known := classifyClient(row.UserAgent)
		// An agent the built-in tables do not recognise may still have an
		// operator-supplied rule; that wins over leaving it unclassified.
		if !known {
			if rname, rbot, ok := matchUserAgentRule(row.UserAgent, rules); ok {
				name, isBot, known = rname, rbot, true
			}
		}
		if isBot {
			botTotal += row.Count
		}
		if known {
			perClient[name] += row.Count
		} else {
			unknown = append(unknown, domain.ClickCount{Label: row.UserAgent, Count: row.Count})
		}
	}

	clients = make([]domain.ClickCount, 0, len(perClient))
	for name, count := range perClient {
		clients = append(clients, domain.ClickCount{Label: name, Count: count})
	}
	sort.Slice(clients, func(i, j int) bool { return clients[i].Count > clients[j].Count })
	sort.Slice(unknown, func(i, j int) bool { return unknown[i].Count > unknown[j].Count })
	return clients, unknown, botTotal, nil
}

// knownBots maps a friendly name to the user-agent substrings (matched
// case-insensitively) that identify it. The first match wins, so a crawler
// carrying several signatures is counted under its most specific name.
var knownBots = []struct {
	Name     string
	Contains []string
}{
	{"OpenAI", []string{"oai-searchbot", "oai-", "gptbot", "chatgpt-user"}},
	{"Anthropic", []string{"claudebot", "claude-", "anthropic"}},
	{"River", []string{"riverbot", "river.ai"}},
	{"Google", []string{"googlebot", "google-inspectiontool", "googleother", "google-read-aloud"}},
	{"Bing / Microsoft", []string{"bingbot", "bingpreview", "msnbot"}},
	{"ByteDance", []string{"bytespider", "bytedance"}},
	{"Huawei Petal", []string{"petalbot", "petalsearch"}},
	{"Apple", []string{"applebot"}},
	{"Yandex", []string{"yandexbot", "yandexmobilebot"}},
	{"Baidu", []string{"baiduspider"}},
	{"DuckDuckGo", []string{"duckduckbot"}},
	{"Meta / Facebook", []string{"facebookexternalhit", "meta-externalagent", "facebookbot"}},
	{"Twitter / X", []string{"twitterbot"}},
	{"LinkedIn", []string{"linkedinbot"}},
	{"Slack", []string{"slackbot"}},
	{"Telegram", []string{"telegrambot"}},
	{"Discord", []string{"discordbot"}},
	{"Amazon", []string{"amazonbot", "awsbot", "amazonadbot"}},
	{"Ahrefs", []string{"ahrefsbot"}},
	{"Semrush", []string{"semrushbot"}},
	{"Majestic", []string{"mj12bot"}},
	{"SEO crawlers", []string{"dataforseobot", "dotbot", "seokicks", "serpstatbot"}},
}

// genericBotMarkers catch crawlers that are not in the table above. Kept narrow
// on purpose: a human browser's user agent should never contain these.
var genericBotMarkers = []string{
	"bot", "spider", "crawl", "slurp", "scrape", "searchbot", "indexer",
	"archive", "scanner", "checker", "harvest", "fetcher",
}

// humanBrowsers maps a browser name to the user-agent substrings (matched
// case-insensitively) that identify it. Order matters: Edge and Opera agents
// also carry "chrome/", and Chrome ones also carry "safari/", so the more
// specific signatures have to be checked first.
var humanBrowsers = []struct {
	Name     string
	Contains []string
}{
	{"Edge", []string{"edg/", "edga/", "edgios/", "microsoft edge"}},
	{"Opera", []string{"opr/", "opera"}},
	{"Samsung Internet", []string{"samsungbrowser"}},
	{"Firefox", []string{"firefox/", "fxios/"}},
	{"Chrome", []string{"chrome/", "crios/"}},
	{"Safari", []string{"safari/"}},
	{"Internet Explorer", []string{"msie", "trident"}},
}

// classifyClient sorts a user agent into a client: a named crawler, a named
// human browser, or neither. The third result reports whether the agent was
// recognised at all - an unrecognised agent (crawler-shaped or not) is listed
// raw on the analytics page so the operator can judge it by hand.
func classifyClient(ua string) (name string, isBot bool, known bool) {
	lower := strings.ToLower(ua)
	for _, bot := range knownBots {
		for _, pattern := range bot.Contains {
			if strings.Contains(lower, pattern) {
				return bot.Name, true, true
			}
		}
	}
	for _, marker := range genericBotMarkers {
		if strings.Contains(lower, marker) {
			return "", true, false
		}
	}
	for _, browser := range humanBrowsers {
		for _, pattern := range browser.Contains {
			if strings.Contains(lower, pattern) {
				return browser.Name, false, true
			}
		}
	}
	return "", false, false
}

// matchUserAgentRule reports whether an operator-supplied rule matches a user
// agent (case-insensitive substring), and the name / crawler verdict to apply.
func matchUserAgentRule(ua string, rules []domain.UserAgentRule) (name string, isBot bool, ok bool) {
	lower := strings.ToLower(ua)
	for _, rule := range rules {
		if rule.Pattern == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(rule.Pattern)) {
			return rule.Name, rule.IsBot, true
		}
	}
	return "", false, false
}

// UserAgentRules lists the operator-supplied classifications, oldest first.
func (s *Store) UserAgentRules(ctx context.Context) ([]domain.UserAgentRule, error) {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := s.collection(userAgentCollection).Find(ctx, bson.M{},
		options.Find().SetSort(bson.D{{Key: "createdAt", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("mongo: list user agent rules: %w", err)
	}
	defer cursor.Close(ctx)

	rules := []domain.UserAgentRule{}
	if err := cursor.All(ctx, &rules); err != nil {
		return nil, fmt.Errorf("mongo: decode user agent rules: %w", err)
	}
	return rules, nil
}

// SaveUserAgentRule records a classification for a user agent. The pattern is
// matched case-insensitively as a substring, so one rule can cover a family of
// agents as well as a single exact one.
func (s *Store) SaveUserAgentRule(ctx context.Context, pattern, name string, isBot bool) error {
	pattern = strings.TrimSpace(pattern)
	name = strings.TrimSpace(name)
	if pattern == "" || name == "" {
		return fmt.Errorf("mongo: a user agent rule needs both a pattern and a name")
	}
	rule := domain.UserAgentRule{
		ID:        bson.NewObjectID(),
		Pattern:   pattern,
		Name:      name,
		IsBot:     isBot,
		CreatedAt: time.Now().UTC(),
	}

	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	if _, err := s.collection(userAgentCollection).InsertOne(ctx, rule); err != nil {
		return fmt.Errorf("mongo: save user agent rule: %w", err)
	}
	return nil
}

// clickLabelCount is the shape of a "$group by one field" result.
type clickLabelCount struct {
	Label string `bson:"_id"`
	Count int64  `bson:"count"`
}

// clickFacetResult is the decoded $facet document. Every facet is a plain
// group-by-one-field pipeline except the top titles (which carry a snapshot of
// the item) and the unique counter (a $count stage).
type clickFacetResult struct {
	Titles []struct {
		ItemID bson.ObjectID `bson:"_id"`
		Title  string        `bson:"title"`
		Link   string        `bson:"link"`
		Source string        `bson:"source"`
		Count  int64         `bson:"count"`
	} `bson:"titles"`
	Sources    []clickLabelCount `bson:"sources"`
	Categories []clickLabelCount `bson:"categories"`
	Languages  []clickLabelCount `bson:"languages"`
	Via        []clickLabelCount `bson:"via"`
	Daily      []clickLabelCount `bson:"daily"`
	Unique     []struct {
		N int64 `bson:"n"`
	} `bson:"unique"`
}

// clickFacet runs every grouped aggregation in one round trip. One pipeline
// with a $facet stage scans the range once instead of once per list.
func (s *Store) clickFacet(ctx context.Context, col *mongo.Collection, inRange bson.M) (clickFacetResult, error) {
	var out clickFacetResult

	group := func(field string, limit int) mongo.Pipeline {
		stages := mongo.Pipeline{
			{{Key: "$match", Value: inRange}},
			{{Key: "$group", Value: bson.M{"_id": field, "count": bson.M{"$sum": 1}}}},
			{{Key: "$sort", Value: bson.M{"count": -1}}},
		}
		if limit > 0 {
			stages = append(stages, bson.D{{Key: "$limit", Value: limit}})
		}
		return stages
	}

	pipeline := mongo.Pipeline{
		{{Key: "$facet", Value: bson.M{
			"titles": mongo.Pipeline{
				{{Key: "$match", Value: inRange}},
				{{Key: "$group", Value: bson.M{
					"_id":    "$itemId",
					"title":  bson.M{"$first": "$title"},
					"link":   bson.M{"$first": "$link"},
					"source": bson.M{"$first": "$source"},
					"count":  bson.M{"$sum": 1},
				}}},
				{{Key: "$sort", Value: bson.M{"count": -1}}},
				{{Key: "$limit", Value: 20}},
			},
			"sources":    group("$source", 10),
			"categories": group("$category", 10),
			"languages":  group("$language", 0),
			"via":        group("$via", 0),
			"daily": mongo.Pipeline{
				{{Key: "$match", Value: inRange}},
				{{Key: "$group", Value: bson.M{
					"_id":   bson.M{"$dateToString": bson.M{"format": "%Y-%m-%d", "date": "$at"}},
					"count": bson.M{"$sum": 1},
				}}},
				{{Key: "$sort", Value: bson.M{"_id": 1}}},
			},
			"unique": mongo.Pipeline{
				{{Key: "$match", Value: inRange}},
				{{Key: "$group", Value: bson.M{"_id": "$itemId"}}},
				{{Key: "$count", Value: "n"}},
			},
		}}},
	}

	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := col.Aggregate(ctx, pipeline)
	if err != nil {
		return out, fmt.Errorf("mongo: aggregate clicks: %w", err)
	}
	defer cursor.Close(ctx)
	// $facet always yields exactly one document - the one holding every facet
	// array - so it is decoded directly. cursor.All cannot be used here: it
	// requires a pointer to a slice, and a single facet document is not one.
	if cursor.Next(ctx) {
		if err := cursor.Decode(&out); err != nil {
			return out, fmt.Errorf("mongo: decode click aggregates: %w", err)
		}
	} else if err := cursor.Err(); err != nil {
		return out, fmt.Errorf("mongo: click aggregates: %w", err)
	}
	return out, nil
}

// recentClicks lists the newest clicks, most recent first. The link of every
// event is sanitized the same way the top titles are.
func (s *Store) recentClicks(ctx context.Context, col *mongo.Collection) ([]domain.ClickEvent, error) {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	cursor, err := col.Find(ctx, bson.M{}, options.Find().
		SetSort(bson.D{{Key: "at", Value: -1}}).
		SetLimit(recentClicksLimit))
	if err != nil {
		return nil, fmt.Errorf("mongo: list recent clicks: %w", err)
	}
	defer cursor.Close(ctx)

	events := []domain.ClickEvent{}
	if err := cursor.All(ctx, &events); err != nil {
		return nil, fmt.Errorf("mongo: decode recent clicks: %w", err)
	}
	for i := range events {
		events[i].Link = safeArticleLink(events[i].Link)
	}
	return events, nil
}

func (s *Store) countClicks(ctx context.Context, col *mongo.Collection, filter bson.M) (int64, error) {
	ctx, cancel := s.opCtx(ctx)
	defer cancel()

	n, err := col.CountDocuments(ctx, filter)
	if err != nil {
		return 0, fmt.Errorf("mongo: count clicks: %w", err)
	}
	return n, nil
}

// labelCounts turns group-by-field rows into the template's list, dropping the
// rows with an empty label (an item stored without a source or category) and
// capping the list.
func labelCounts(rows []clickLabelCount, limit int) []domain.ClickCount {
	out := []domain.ClickCount{}
	for _, row := range rows {
		if row.Label == "" {
			continue
		}
		out = append(out, domain.ClickCount{Label: row.Label, Count: row.Count})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// fillDaily turns the days that have clicks into a full series: every day of
// the range, oldest first, zero for the days nothing was clicked. A chart that
// only drew the busy days would hide the quiet ones.
func fillDaily(rows []clickLabelCount, from time.Time, days int) []domain.ClickCount {
	counts := make(map[string]int64, len(rows))
	for _, row := range rows {
		counts[row.Label] = row.Count
	}
	out := make([]domain.ClickCount, 0, days)
	for i := 0; i < days; i++ {
		label := from.AddDate(0, 0, i).Format("2006-01-02")
		out = append(out, domain.ClickCount{Label: label, Count: counts[label]})
	}
	return out
}

// safeArticleLink keeps only http and https links. News item links come from
// publisher feeds and are rendered as hrefs in the admin UI, so anything else
// ("javascript:...", "data:...") is dropped rather than passed through.
func safeArticleLink(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return link
}
