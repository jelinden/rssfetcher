package rss

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
)

// entityRef matches any character reference: &name; or &#123; / &#x1F;.
var entityRef = regexp.MustCompile(`&(#?[a-zA-Z0-9]+);`)

// sanitizeHTMLEntities rewrites character references that strict XML does not
// accept into forms it does.
//
// XML allows only five predefined entities (&amp; &lt; &gt; &quot; &apos;)
// plus numeric references, but many publishers - WordPress in particular -
// emit HTML named entities such as &auml; in their feeds. Strict parsers
// (Go's encoding/xml, xmllint, feed validators) reject those documents even
// though every feed reader in practice understands them.
//
// A reference that html.UnescapeString recognises as a named HTML entity but
// that is not one of the five XML entities is rewritten into its decimal
// numeric form (&auml; becomes &#228;), which is semantically identical and
// accepted everywhere. Unknown references, valid XML entities and numeric
// references are left untouched, and CDATA sections are never modified: their
// content is text, not markup, so rewriting it would corrupt the payload.
func sanitizeHTMLEntities(data []byte) []byte {
	if !bytes.ContainsRune(data, '&') {
		return data
	}

	cdataOpen := []byte("<![CDATA[")
	cdataClose := []byte("]]>")

	var out []byte
	rest := data
	for {
		open := bytes.Index(rest, cdataOpen)
		if open < 0 {
			out = append(out, rewriteEntities(rest)...)
			return out
		}
		out = append(out, rewriteEntities(rest[:open])...)
		out = append(out, cdataOpen...)
		rest = rest[open+len(cdataOpen):]
		if close := bytes.Index(rest, cdataClose); close < 0 {
			// Unterminated CDATA: copy the remainder verbatim.
			out = append(out, rest...)
			return out
		} else {
			out = append(out, rest[:close+len(cdataClose)]...)
			rest = rest[close+len(cdataClose):]
		}
	}
}

// rewriteEntities applies the entity rewrite outside of CDATA sections.
func rewriteEntities(data []byte) []byte {
	return entityRef.ReplaceAllFunc(data, func(m []byte) []byte {
		s := string(m)
		// Numeric references (&#123;, &#x1F;) are already valid XML.
		if len(s) > 2 && s[1] == '#' {
			return m
		}
		// The five XML predefined entities are valid; leave them alone so
		// &amp; does not become a double escape.
		switch s {
		case "&amp;", "&lt;", "&gt;", "&quot;", "&apos;":
			return m
		}
		// If the html package does not know the name it returns the input
		// unchanged; nothing to do then.
		decoded := html.UnescapeString(s)
		if decoded == s {
			return m
		}
		// Decode the entity again to get the exact rune count (a decoded
		// string may be multiple runes, e.g. &fjlig;).
		runes := []rune(decoded)
		var b []byte
		for _, r := range runes {
			b = append(b, []byte(fmt.Sprintf("&#%d;", r))...)
		}
		return b
	})
}
