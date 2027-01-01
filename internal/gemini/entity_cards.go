package gemini

import (
	"html"
	"regexp"
	"strings"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
)

// EntityCard represents a structured entity/shopping card attached to a Gemini
// candidate (WebChannel f5.f13.f16 / StreamGenerate c12["16"]) or referenced
// inline via <EntityCard .../>.
type EntityCard struct {
	EntityID     string `json:"entity_id"`
	EntityType   string `json:"entity_type,omitempty"`
	Title        string `json:"title,omitempty"`
	URL          string `json:"url,omitempty"`
	Price        string `json:"price,omitempty"`
	Brand        string `json:"brand,omitempty"`
	Merchant     string `json:"merchant,omitempty"`
	ThumbnailURL string `json:"thumbnail_url,omitempty"`
}

var (
	entityCardTagRe  = regexp.MustCompile(`(?is)<EntityCard\b([^>]*)/?>`)
	entityCardAttrRe = regexp.MustCompile(`(?is)([A-Za-z_:][\w:.-]*)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	multiBlankLineRe = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
)

func parseEntityCardAttrs(raw string) map[string]string {
	out := make(map[string]string)
	for _, m := range entityCardAttrRe.FindAllStringSubmatch(raw, -1) {
		val := m[2]
		if val == "" {
			val = m[3]
		}
		out[strings.ToLower(m[1])] = strings.TrimSpace(html.UnescapeString(val))
	}
	return out
}

func isHTTPURL(raw string) bool {
	u := strings.TrimSpace(raw)
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

// trimTrailingEntityCardTag holds back any incomplete trailing <EntityCard...
// prefix (plus its immediately preceding whitespace/newlines) during streaming
// so partial XML tags never flash to clients or cause prefix revisions once
// the tag closes and is sanitized.
func trimTrailingEntityCardTag(s string) string {
	idx := strings.LastIndexByte(s, '<')
	if idx < 0 {
		return s
	}
	tail := s[idx:]
	if strings.ContainsRune(tail, '>') {
		return s
	}
	lower := strings.ToLower(tail)
	const openPrefix = "<entitycard"
	matched := false
	if len(lower) <= len(openPrefix) {
		matched = strings.HasPrefix(openPrefix, lower)
	} else if strings.HasPrefix(lower, openPrefix) {
		next := lower[len(openPrefix)]
		matched = next == ' ' || next == '\t' || next == '\r' || next == '\n' || next == '/'
	}
	if !matched {
		return s
	}
	cut := idx
	for cut > 0 {
		c := s[cut-1]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			cut--
			continue
		}
		break
	}
	return s[:cut]
}

// ExtractAndSanitizeEntityCards strips complete <EntityCard .../> markup from
// text deterministically (removing standalone card lines cleanly and replacing
// inline mid-sentence tags with their title) and returns the parsed card refs.
func ExtractAndSanitizeEntityCards(text string) (string, []EntityCard) {
	if text == "" || !strings.Contains(strings.ToLower(text), "<entitycard") {
		return text, nil
	}
	matches := entityCardTagRe.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text, nil
	}

	var (
		cards []EntityCard
		b     strings.Builder
		pos   int
	)
	b.Grow(len(text))

	for _, m := range matches {
		start, end := m[0], m[1]
		attrRaw := ""
		if len(m) >= 4 && m[2] >= 0 && m[3] >= 0 {
			attrRaw = text[m[2]:m[3]]
		}
		attrs := parseEntityCardAttrs(attrRaw)
		card := EntityCard{
			EntityID:   attrs["entity_id"],
			EntityType: strings.ToLower(attrs["entity_type"]),
			Title:      attrs["title"],
		}
		if u := attrs["url"]; isHTTPURL(u) {
			card.URL = u
		}
		if card.EntityID != "" || card.Title != "" || card.URL != "" {
			cards = append(cards, card)
		}

		// Determine if this tag sits on its own standalone line.
		lineStart := start
		for lineStart > pos && (text[lineStart-1] == ' ' || text[lineStart-1] == '\t') {
			lineStart--
		}
		atLineStart := lineStart == 0 || text[lineStart-1] == '\n'

		lineEnd := end
		for lineEnd < len(text) && (text[lineEnd] == ' ' || text[lineEnd] == '\t' || text[lineEnd] == '\r') {
			lineEnd++
		}
		atLineEnd := lineEnd == len(text) || text[lineEnd] == '\n'

		if atLineStart && atLineEnd {
			if lineEnd < len(text) && text[lineEnd] == '\n' {
				b.WriteString(text[pos:lineStart])
				pos = lineEnd + 1
			} else {
				// Standalone at end of string: also drop trailing blank lines right before it.
				trimEnd := lineStart
				for trimEnd > pos && (text[trimEnd-1] == '\n' || text[trimEnd-1] == '\r' || text[trimEnd-1] == ' ' || text[trimEnd-1] == '\t') {
					trimEnd--
				}
				b.WriteString(text[pos:trimEnd])
				pos = lineEnd
			}
			continue
		}

		// Inline mid-sentence tag: replace cleanly with its title so prose stays grammatical.
		b.WriteString(text[pos:start])
		if card.Title != "" {
			b.WriteString(card.Title)
		}
		pos = end
	}

	b.WriteString(text[pos:])
	cleaned := multiBlankLineRe.ReplaceAllString(b.String(), "\n\n")
	return cleaned, cards
}

func entityCardKey(c EntityCard) string {
	if id := strings.TrimSpace(c.EntityID); id != "" {
		return "id:" + id
	}
	if u := strings.TrimSpace(c.URL); u != "" {
		return "url:" + u
	}
	if t := strings.ToLower(strings.TrimSpace(c.Title)); t != "" {
		return "title:" + t
	}
	return ""
}

// MergeEntityCards merges entity cards deduplicated by entity_id (falling back
// to URL or title), enriching existing entries with any newly discovered
// metadata such as shopping URL, price, brand, merchant, or richer display title.
func MergeEntityCards(existing, incoming []EntityCard) []EntityCard {
	if len(incoming) == 0 {
		return existing
	}
	out := append([]EntityCard(nil), existing...)
	index := make(map[string]int, len(out)+len(incoming))
	for i, c := range out {
		if k := entityCardKey(c); k != "" {
			index[k] = i
		}
	}
	for _, c := range incoming {
		c.EntityID = strings.TrimSpace(c.EntityID)
		c.EntityType = strings.ToLower(strings.TrimSpace(c.EntityType))
		c.Title = strings.TrimSpace(c.Title)
		c.URL = strings.TrimSpace(c.URL)
		c.Price = strings.TrimSpace(c.Price)
		c.Brand = strings.TrimSpace(c.Brand)
		c.Merchant = strings.TrimSpace(c.Merchant)
		c.ThumbnailURL = strings.TrimSpace(c.ThumbnailURL)
		if !isHTTPURL(c.URL) {
			c.URL = ""
		}
		if !isHTTPURL(c.ThumbnailURL) {
			c.ThumbnailURL = ""
		}
		k := entityCardKey(c)
		if k == "" {
			continue
		}
		if idx, ok := index[k]; ok {
			dst := &out[idx]
			if dst.EntityID == "" {
				dst.EntityID = c.EntityID
			}
			if dst.EntityType == "" {
				dst.EntityType = c.EntityType
			}
			if dst.Title == "" || (c.Title != "" && len(c.Title) > len(dst.Title)) {
				dst.Title = c.Title
			}
			if dst.URL == "" {
				dst.URL = c.URL
			}
			if dst.Price == "" {
				dst.Price = c.Price
			}
			if dst.Brand == "" {
				dst.Brand = c.Brand
			}
			if dst.Merchant == "" {
				dst.Merchant = c.Merchant
			}
			if dst.ThumbnailURL == "" {
				dst.ThumbnailURL = c.ThumbnailURL
			}
			continue
		}
		index[k] = len(out)
		out = append(out, c)
	}
	return out
}

// parseWebChannelEntityCards extracts shopping/product entity cards from
// WebChannel candidate f5.f13.f16.
func parseWebChannelEntityCards(f13Fields []proto.Field) []EntityCard {
	entries := proto.GetAll(f13Fields, 16)
	if len(entries) == 0 {
		return nil
	}
	var (
		cards         []EntityCard
		displayTitles []string
	)
	for _, ef := range entries {
		if ef.Wire != proto.WireBytes || len(ef.Bytes) == 0 {
			continue
		}
		entry, err := proto.Decode(ef.Bytes)
		if err != nil {
			continue
		}
		// Link-title sibling entry: f1.f1="http://googleusercontent.com/shopping_content/..._link", f9="Full Product Title"
		if f9, ok := proto.Get(entry, 9); ok && f9.Wire == proto.WireBytes {
			if dt := strings.TrimSpace(string(f9.Bytes)); dt != "" {
				displayTitles = append(displayTitles, dt)
			}
		}
		for _, pf := range proto.GetAll(entry, 4) {
			if pf.Wire != proto.WireBytes || len(pf.Bytes) == 0 {
				continue
			}
			prod, err := proto.Decode(pf.Bytes)
			if err != nil {
				continue
			}
			var card EntityCard
			card.EntityType = "product"
			if f, ok := proto.Get(prod, 20); ok && f.Wire == proto.WireBytes {
				card.EntityID = strings.TrimSpace(string(f.Bytes))
			}
			if card.EntityID == "" {
				if f27, ok, err := proto.SubMessage(prod, 27); err == nil && ok {
					if f, ok := proto.Get(f27, 1); ok && f.Wire == proto.WireBytes {
						card.EntityID = strings.TrimSpace(string(f.Bytes))
					}
				}
			}
			if card.EntityID == "" {
				if f19, ok, err := proto.SubMessage(prod, 19); err == nil && ok {
					if sub, ok, err := proto.SubMessage(f19, 1); err == nil && ok {
						if f, ok := proto.Get(sub, 1); ok && f.Wire == proto.WireBytes {
							card.EntityID = strings.TrimSpace(string(f.Bytes))
						}
					}
				}
			}
			if f, ok := proto.Get(prod, 11); ok && f.Wire == proto.WireBytes {
				card.Title = strings.TrimSpace(string(f.Bytes))
			}
			if f, ok := proto.Get(prod, 13); ok && f.Wire == proto.WireBytes {
				if u := strings.TrimSpace(string(f.Bytes)); isHTTPURL(u) {
					card.URL = u
				}
			}
			if f, ok := proto.Get(prod, 14); ok && f.Wire == proto.WireBytes {
				card.Price = strings.TrimSpace(string(f.Bytes))
			}
			if f, ok := proto.Get(prod, 21); ok && f.Wire == proto.WireBytes {
				card.Brand = strings.TrimSpace(string(f.Bytes))
			}
			if f, ok := proto.Get(prod, 28); ok && f.Wire == proto.WireBytes {
				card.Merchant = strings.TrimSpace(string(f.Bytes))
			}
			if f27, ok, err := proto.SubMessage(prod, 27); err == nil && ok {
				if f27_3, ok, err := proto.SubMessage(f27, 3); err == nil && ok {
					if f, ok := proto.Get(f27_3, 1); ok && f.Wire == proto.WireBytes {
						if u := strings.TrimSpace(string(f.Bytes)); isHTTPURL(u) {
							card.ThumbnailURL = u
						}
					}
				}
			}
			if card.ThumbnailURL == "" {
				if f16, ok, err := proto.SubMessage(prod, 16); err == nil && ok {
					if m1, ok, err := proto.SubMessage(f16, 1); err == nil && ok {
						if m2, ok, err := proto.SubMessage(m1, 1); err == nil && ok {
							if f, ok := proto.Get(m2, 1); ok && f.Wire == proto.WireBytes {
								if u := strings.TrimSpace(string(f.Bytes)); isHTTPURL(u) {
									card.ThumbnailURL = u
								}
							}
						}
					}
				}
			}
			if card.EntityID != "" || card.URL != "" {
				cards = MergeEntityCards(cards, []EntityCard{card})
			}
		}
	}
	if len(cards) == 1 && len(displayTitles) == 1 && len(displayTitles[0]) > len(cards[0].Title) {
		cards[0].Title = displayTitles[0]
	}
	return cards
}

// extractEntityCards parses shopping/product entity cards from StreamGenerate
// JSPB candidate c[12]["16"] (slot 15).
func extractEntityCards(c []any) []EntityCard {
	c12 := jspbField(c, 12)
	if c12 == nil {
		return nil
	}
	c16, ok := jspbSubField(c12, 15).([]any)
	if !ok || len(c16) == 0 {
		return nil
	}
	var (
		cards         []EntityCard
		displayTitles []string
	)
	for _, entryAny := range c16 {
		entry, ok := entryAny.([]any)
		if !ok {
			continue
		}
		if len(entry) > 8 {
			if dt, ok := entry[8].(string); ok && strings.TrimSpace(dt) != "" {
				displayTitles = append(displayTitles, strings.TrimSpace(dt))
			}
		}
		if len(entry) <= 3 {
			continue
		}
		prods, ok := entry[3].([]any)
		if !ok {
			continue
		}
		for _, prodAny := range prods {
			prod, ok := prodAny.([]any)
			if !ok {
				continue
			}
			strAt := func(idx int) string {
				if idx < len(prod) {
					if s, ok := prod[idx].(string); ok {
						return strings.TrimSpace(s)
					}
				}
				return ""
			}
			var card EntityCard
			card.EntityType = "product"
			card.EntityID = strAt(19)
			card.Title = strAt(10)
			if u := strAt(12); isHTTPURL(u) {
				card.URL = u
			}
			card.Price = strAt(13)
			card.Brand = strAt(20)
			card.Merchant = strAt(27)
			if len(prod) > 26 {
				if f27, ok := prod[26].([]any); ok {
					if card.EntityID == "" && len(f27) > 0 {
						if s, ok := f27[0].(string); ok {
							card.EntityID = strings.TrimSpace(s)
						}
					}
					if len(f27) > 2 {
						if imgArr, ok := f27[2].([]any); ok && len(imgArr) > 0 {
							if u, ok := imgArr[0].(string); ok && isHTTPURL(u) {
								card.ThumbnailURL = strings.TrimSpace(u)
							}
						}
					}
				}
			}
			if card.EntityID != "" || card.URL != "" {
				cards = MergeEntityCards(cards, []EntityCard{card})
			}
		}
	}
	if len(cards) == 1 && len(displayTitles) == 1 && len(displayTitles[0]) > len(cards[0].Title) {
		cards[0].Title = displayTitles[0]
	}
	return cards
}
