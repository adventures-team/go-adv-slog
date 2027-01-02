package logmask

import (
	"regexp"
	"slices"
	"strings"
)

// RegexpMasker masks the values of named fields in free text: an error
// message carrying a URL, or a response body that failed to parse as JSON.
// The values are masked with [MaskString].
//
// It recognizes three syntaxes, and a field is matched by its exact,
// case-sensitive name:
//
//   - a URL query or a form body: name=value
//   - JSON-like text: "name":"value", "name":123, "name":{...}, also when the
//     text is cut short or the JSON sits escaped inside a string
//   - XML-like text: <name>value</name>, name="value"
//
// It is unreliable by nature. A value in any other syntax, or given without
// the name of its field, passes through unmasked; a value that cannot be
// delimited is masked up to the end of the text. Use it where structured
// masking ([ValuesMasker], [XPathMasker]) cannot be applied, not instead of
// it.
type RegexpMasker struct {
	fields []fieldPatterns
}

// fieldPatterns locates one field in the supported syntaxes. Every regular
// expression but the first two captures the value in its submatches.
type fieldPatterns struct {
	jsonKey       *regexp.Regexp // "name": — the value follows
	xmlOpen       *regexp.Regexp // <name> or <name attr="x"> — the content follows
	xmlClose      string         // </name>
	escapedString *regexp.Regexp // \"name\":\"value — JSON escaped inside a string
	escapedScalar *regexp.Regexp // \"name\":123
	attribute     *regexp.Regexp // name="value" or name='value'
	pair          *regexp.Regexp // name=value
}

// span is a part of the text holding a value to mask.
type span struct {
	start, end int
	// placeholder is set for a value replaced as a whole — what is not a
	// string in JSON, see [XPathMasker]
	placeholder bool
}

// NewRegexpMasker creates a masker for the fields with the given names; empty
// and repeated names are skipped. The regular expressions are compiled here,
// so create the masker once.
func NewRegexpMasker(names []string) RegexpMasker {
	fields := make([]fieldPatterns, 0, len(names))

	for i, name := range names {
		if name == "" || slices.Contains(names[:i], name) {
			continue
		}

		quoted := regexp.QuoteMeta(name)
		escapedKey := `\\"` + quoted + `\\"\s*:\s*`

		fields = append(fields, fieldPatterns{
			jsonKey:       regexp.MustCompile(`"` + quoted + `"\s*:\s*`),
			xmlOpen:       regexp.MustCompile(`<` + quoted + `(?:\s[^<>]*)?>`),
			xmlClose:      "</" + name + ">",
			escapedString: regexp.MustCompile(escapedKey + `\\"([^"\\]*)`),
			escapedScalar: regexp.MustCompile(escapedKey + `([^\s\\",}\]]+)`),
			attribute:     regexp.MustCompile(`(?:^|[\s<])` + quoted + `\s*=\s*(?:"([^"]*)|'([^']*))`),
			// a quote cannot start the value: that is the attribute syntax
			pair: regexp.MustCompile(`(?:^|[?&;,\s"'>({\[])` + quoted + `=([^&;\s"'<>)}\]]+)`),
		})
	}

	return RegexpMasker{fields: fields}
}

// MaskText returns s with the values of the masker's fields masked.
//
// A broken text is ambiguous: what looks like a value may hold the name
// another value is recognized by. So the values are located in the text as it
// is and masked afterwards, all at once — masking them one after another would
// let a replacement wipe out such a name — and the search for the next name
// goes on from the start of a value, not from its end. Values found inside
// one another are masked as one.
func (m RegexpMasker) MaskText(s string) string {
	var spans []span

	for _, f := range m.fields {
		spans = f.appendJSON(spans, s)
		spans = f.appendXML(spans, s)
		spans = appendSubmatches(spans, f.escapedString, s)
		spans = appendSubmatches(spans, f.escapedScalar, s)
		spans = appendSubmatches(spans, f.attribute, s)
		spans = appendSubmatches(spans, f.pair, s)
	}

	if len(spans) == 0 {
		return s
	}

	slices.SortStableFunc(spans, func(a, b span) int { return a.start - b.start })

	var b strings.Builder

	last := 0

	for i := 0; i < len(spans); i++ {
		sp := spans[i]

		// values found inside one another are masked as one
		for i+1 < len(spans) && spans[i+1].start < sp.end {
			i++

			sp.end = max(sp.end, spans[i].end)
			sp.placeholder = false
		}

		b.WriteString(s[last:sp.start])

		if sp.placeholder {
			b.WriteString(`"` + sensitivePlaceholder + `"`)
		} else {
			b.WriteString(MaskString(s[sp.start:sp.end]))
		}

		last = sp.end
	}

	b.WriteString(s[last:])

	return b.String()
}

// appendSubmatches adds the spans of the submatches of every match of re. The
// matches may overlap: the next one is looked for from the start of the value
// just found.
func appendSubmatches(spans []span, re *regexp.Regexp, s string) []span {
	pos := 0

	for {
		m := re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			return spans
		}

		next := pos + m[1]

		for group := 2; group < len(m); group += 2 {
			if m[group] >= 0 {
				spans = append(spans, span{start: pos + m[group], end: pos + m[group+1]})
				next = pos + m[group]
			}
		}

		pos = next
	}
}

// appendJSON adds the spans of the values following the field's key in
// JSON-like text. The text may be broken, so the values are delimited by
// hand, see jsonValue.
func (f fieldPatterns) appendJSON(spans []span, s string) []span {
	last := 0

	for {
		loc := f.jsonKey.FindStringIndex(s[last:])
		if loc == nil {
			return spans
		}

		start := last + loc[1]

		value := jsonValue(s[start:])
		if value.end > 0 {
			value.start += start
			value.end += start
			spans = append(spans, value)
		}

		last = start
	}
}

// jsonValue returns the span to mask in the JSON value s starts with: a string
// up to its closing quote, an object or an array up to the matching bracket,
// anything else up to a delimiter. A value the text ends in the middle of
// extends to the end of the text. The span is empty when there is no value.
//
// Of a string the content is masked and the quotes stay; anything else is
// replaced with the placeholder as a whole.
func jsonValue(s string) span {
	if s == "" {
		return span{}
	}

	switch s[0] {
	case '"':
		end, closed := jsonStringEnd(s)
		if closed {
			end--
		}

		return span{start: 1, end: end}

	case '{', '[':
		return span{end: jsonStructEnd(s), placeholder: true}
	}

	end := strings.IndexAny(s, ",}] \t\r\n")
	if end < 0 {
		end = len(s)
	}

	return span{end: end, placeholder: true}
}

// jsonStringEnd returns the length of the JSON string s starts with, quotes
// included, and whether the string is closed.
func jsonStringEnd(s string) (end int, closed bool) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++ // the escaped character cannot close the string
		case '"':
			return i + 1, true
		}
	}

	return len(s), false
}

// jsonStructEnd returns the length of the JSON object or array s starts with.
func jsonStructEnd(s string) int {
	depth := 0

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			end, _ := jsonStringEnd(s[i:])
			i += end - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--

			if depth == 0 {
				return i + 1
			}
		}
	}

	return len(s)
}

// appendXML adds the spans of the content of the field's elements in XML-like
// text: up to the closing tag, or up to the end of the text when there is
// none.
func (f fieldPatterns) appendXML(spans []span, s string) []span {
	last := 0

	for {
		loc := f.xmlOpen.FindStringIndex(s[last:])
		if loc == nil {
			return spans
		}

		open, start := last+loc[0], last+loc[1]

		last = start

		if strings.HasSuffix(s[open:start], "/>") {
			continue // an empty element has no content
		}

		end := len(s)
		if i := strings.Index(s[start:], f.xmlClose); i >= 0 {
			end = start + i
		}

		spans = append(spans, span{start: start, end: end})
	}
}
