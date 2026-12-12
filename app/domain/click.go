package domain

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ClickEvent is one recorded click on a news title. The documents are written
// by newsfeedreader (the public site) to the clickcollection; rssfetcher only
// reads them, for the analytics page. The bson tags mirror the writer's
// domain.ClickEvent - the two must be kept in sync by hand, as they live in
// separate repositories.
type ClickEvent struct {
	ID     bson.ObjectID `bson:"_id"`
	ItemID bson.ObjectID `bson:"itemId"`

	Title    string `bson:"title"`
	Link     string `bson:"link"`
	Source   string `bson:"source"`
	Language string `bson:"language"`
	Category string `bson:"category"`

	// At is when the click happened, in UTC.
	At time.Time `bson:"at"`

	// Via is "server" (the click passed through the site's redirect endpoint)
	// or "client" (the browser's beacon reported it).
	Via string `bson:"via"`

	Page     string `bson:"page,omitempty"`
	Referrer string `bson:"referrer,omitempty"`

	UserAgent string `bson:"userAgent,omitempty"`
	IP        string `bson:"ip,omitempty"`
}

// ClickCount is one row of a grouped list: a title, source, category, language
// or day, and how many clicks it got.
type ClickCount struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

// ClickedItem is a "top title" row: one article and how often it was clicked.
type ClickedItem struct {
	ItemID bson.ObjectID `json:"itemId"`
	Title  string        `json:"title"`
	Link   string        `json:"link"`
	Source string        `json:"source"`
	Count  int64         `json:"count"`
}

// ClickAnalytics is everything the analytics page renders for one time range.
// Total is the all-time count; everything else is scoped to the range.
type ClickAnalytics struct {
	Days  int       `json:"days"`
	From  time.Time `json:"from"`
	Total int64     `json:"total"`

	InRange       int64 `json:"inRange"`
	Today         int64 `json:"today"`
	Unique        int64 `json:"unique"`
	Server        int64 `json:"server"`
	Client        int64 `json:"client"`
	TopTitles     []ClickedItem
	TopSources    []ClickCount
	TopCategories []ClickCount
	Languages     []ClickCount

	// Daily holds one row per day of the range, oldest first, with Label as
	// "2006-01-02" (UTC). Days without a click are included with Count 0, so
	// the chart shows gaps instead of hiding them.
	Daily []ClickCount

	// Recent is the newest clicks, most recent first.
	Recent []ClickEvent

	// Clients is the per-client click counts in the range, most clicked
	// first. It mixes the crawlers that follow the site's links (search and AI
	// bots among them) with the human browsers that clicked, so one table shows
	// where the traffic really comes from.
	Clients []ClickCount
	// ClientBlocked maps a client name to how many of its requests the site
	// refused (429) in the range - crawler budget overruns and blocked
	// crawlers. Clients with no refusals are absent (the table shows 0).
	ClientBlocked map[string]int64
	// Unknown lists the user agents that matched neither a known bot nor a
	// known browser, each with its click count. The page shows them raw so the
	// operator can decide whether each one is a crawler or a real browser and
	// then add it to the tables in app/mongo/clicks.go.
	Unknown []ClickCount
	// BotTotal and HumanTotal split the range's clicks by whether the visitor
	// was a crawler; HumanTotal = InRange - BotTotal.
	BotTotal   int64
	HumanTotal int64

	// TopIPs are the busiest client addresses in the range, summed from the
	// per-IP request counters the site records. The page offers a
	// block/unblock control per row.
	TopIPs []ClickCount
	// BlockedIPs are the addresses currently blocked from the site; they get
	// the same limit page an over-budget bot does.
	BlockedIPs []string
}

// UserAgentRule is an operator-supplied classification for a user agent that
// the built-in tables do not recognise: a substring to look for in the agent
// and the name / crawler verdict to apply when it matches. Rules are saved
// from the analytics page, so an unknown agent can be named without a code
// change and a redeploy.
type UserAgentRule struct {
	ID        bson.ObjectID `bson:"_id"`
	Pattern   string        `bson:"pattern"`
	Name      string        `bson:"name"`
	IsBot     bool          `bson:"isBot"`
	CreatedAt time.Time     `bson:"createdAt"`
}

// ChartBar is one bar of the daily chart, with its geometry already computed:
// the admin UI has no JavaScript (its CSP allows none), so the template only
// places what Go has measured.
type ChartBar struct {
	Label string
	Count int64
	// X, Y, Width and Height are SVG user units inside the chart's viewBox.
	X      int
	Y      int
	Width  int
	Height int
	// LabelX is the horizontal centre of the bar, where the day label is
	// anchored (text-anchor middle), so labels sit under their bar.
	LabelX int
	// ShowLabel marks the days whose date is printed under the bar (the first
	// day, the last day, and every few days in between).
	ShowLabel bool
}

// AnalyticsPage is the template payload of /analytics/.
type AnalyticsPage struct {
	Page
	ClickAnalytics

	// DaysAvailable are the range choices offered by the selector.
	DaysAvailable []int
	// Chart is the daily bar chart, ready to render.
	Chart []ChartBar
	// MaxCount is the busiest day in the range, for the chart's scale; zero
	// when there are no clicks at all.
	MaxCount int64
}
