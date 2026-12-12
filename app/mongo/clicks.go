package mongo

import (
	"context"
	"fmt"
	"net/url"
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
	return out, nil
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
