package rss

import (
	"strings"
	"testing"
)

// The WordPress feed at viimeistamuruamyoten.com uses HTML named entities
// (&auml;, &ouml;) that strict XML parsers reject. They must be decoded, not
// dropped.
func TestParseRSS2HTMLEntities(t *testing.T) {
	body := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>Viimeist&auml; murua my&ouml;ten</title>
<link>https://example.com/feed/</link>
<description>Food blog</description>
<item>
<title>&Auml;rl&auml;s konijn &amp; k&auml;rpitsnails</title>
<link>https://example.com/1</link>
<guid>1</guid>
<pubDate>Tue, 08 Dec 2026 12:08:49 +0000</pubDate>
<description><![CDATA[Body with &auml; that must stay literal]]></description>
</item>
</channel></rss>`

	feed, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if want := "Viimeistä murua myöten"; feed.Title != want {
		t.Errorf("title = %q, want %q", feed.Title, want)
	}
	if len(feed.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(feed.Items))
	}
	if want := "Ärläs konijn & kärpitsnails"; feed.Items[0].Title != want {
		t.Errorf("item title = %q, want %q", feed.Items[0].Title, want)
	}
	// CDATA content is text, not markup: entities inside it must not be
	// rewritten or the stored body is corrupted.
	if !strings.Contains(feed.Items[0].Content, "&auml;") {
		t.Errorf("CDATA body was modified: %q", feed.Items[0].Content)
	}
}

func TestSanitizeHTMLEntities(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{`&auml;`, `&#228;`},
		{`&Auml;`, `&#196;`},
		{`&ouml;`, `&#246;`},
		{`&amp;`, `&amp;`},                     // valid XML entity, untouched
		{`&lt;`, `&lt;`},                       // valid XML entity, untouched
		{`&#228;`, `&#228;`},                   // numeric, untouched
		{`&#x00E4;`, `&#x00E4;`},               // hex numeric, untouched
		{`&unknownentity;`, `&unknownentity;`}, // not a known entity, untouched
		{`plain text`, `plain text`},
		{`a &auml; b &amp; c`, `a &#228; b &amp; c`},
		{`<![CDATA[&auml;]]>`, `<![CDATA[&auml;]]>`}, // CDATA untouched
	}
	for _, c := range cases {
		if got := string(sanitizeHTMLEntities([]byte(c.in))); got != c.want {
			t.Errorf("sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
