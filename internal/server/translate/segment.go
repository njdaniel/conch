package translate

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/njdaniel/conch/pkg/schema"
)

// What is sent to the provider (design §4.2). A body is parsed by the rules
// the clients render it by (web/src/Linkified.tsx) into prose and the spans
// that are never sent: fenced code blocks, inline code, URLs, @mentions,
// :custom: emoji and the || spoiler delimiters. A spoiler's content is a
// segment of its own, so a provider cannot move hidden text into view.
// Inside a prose segment each inline span becomes a numbered placeholder;
// after translation every placeholder must come back exactly once, or the
// result is markup_lost, never a translation with a broken mention or link.
// Inline emphasis markers (**, ***, ~~) are dropped from what is sent and are
// not carried into translations in this slice; the original keeps them.

// placeholderOpen and placeholderClose wrap a placeholder's number. They are
// rare in prose and are not split by a tokenizer into something it would
// translate.
const (
	placeholderOpen  = "⟦"
	placeholderClose = "⟧"
)

var placeholderRE = regexp.MustCompile(placeholderOpen + `([0-9]+)` + placeholderClose)

// span is an original span kept verbatim.
type span struct {
	kind schema.TranslationPartKind
	text string
}

// segment is one run of prose with its placeholders.
type segment struct {
	text  string // with placeholders
	spans []span // placeholder i stands for spans[i]
	send  bool   // it holds a letter, so it is sent
	// units are text cut to the request size, and seps the whitespace each
	// cut removed, joined back after translation.
	units []string
	seps  []string
}

// piece is one element of a parsed body, in order.
type piece struct {
	kind  schema.TranslationPartKind // text (a segment), code_block, or spoiler
	seg   int                        // text: the segment's index
	text  string                     // code_block: the code
	inner []piece                    // spoiler: its pieces (text segments only)
}

// Parsed is a body split into what is sent and what is kept.
type Parsed struct {
	pieces   []piece
	segments []segment
	units    []string // every sent segment's units, in order
	unitSeg  []int    // the segment each unit belongs to
}

// Parse splits body. maxChars bounds one unit sent (0 is no bound): a longer
// segment is cut at whitespace, or between characters where it has none.
func Parse(body string, maxChars int) Parsed {
	p := &Parsed{}
	lines := strings.Split(body, "\n")
	var chunk []string
	flush := func() {
		if len(chunk) == 0 {
			return
		}
		text := strings.Join(chunk, "\n")
		chunk = nil
		if strings.TrimSpace(text) == "" {
			return
		}
		p.pieces = append(p.pieces, p.inline(text, false)...)
	}
	for i := 0; i < len(lines); {
		line := lines[i]
		if !strings.HasPrefix(line, "```") {
			chunk = append(chunk, line)
			i++
			continue
		}
		flush()
		start := i
		i++
		var code []string
		for i < len(lines) && !strings.HasPrefix(lines[i], "```") {
			code = append(code, lines[i])
			i++
		}
		if i < len(lines) {
			i++
		}
		text := strings.Join(code, "\n")
		if strings.TrimSpace(text) == "" {
			text = strings.Join(lines[start:i], "\n")
		}
		p.pieces = append(p.pieces, piece{kind: schema.TranslationPartCodeBlock, text: text})
	}
	flush()
	for i := range p.segments {
		s := &p.segments[i]
		if !s.send {
			continue
		}
		s.units, s.seps = cut(s.text, maxChars)
		for _, u := range s.units {
			p.units = append(p.units, u)
			p.unitSeg = append(p.unitSeg, i)
		}
	}
	return *p
}

// inline parses a run of text with no code block in it. Inside a spoiler
// there is no other spoiler: its content ends at the first closing ||.
func (p *Parsed) inline(text string, inSpoiler bool) []piece {
	var out []piece
	var b strings.Builder
	var spans []span
	flush := func() {
		if b.Len() == 0 && len(spans) == 0 {
			return
		}
		out = append(out, p.addSegment(b.String(), spans))
		b.Reset()
		spans = nil
	}
	addSpan := func(kind schema.TranslationPartKind, s string) {
		b.WriteString(placeholderOpen + strconv.Itoa(len(spans)) + placeholderClose)
		spans = append(spans, span{kind: kind, text: s})
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == '\\' && i+1 < len(text) && strings.IndexByte("*`~|[]\\", text[i+1]) >= 0:
			b.WriteByte(text[i+1])
			i += 2
			continue
		case c == '`':
			if j := strings.IndexByte(text[i+1:], '`'); j > 0 && !strings.Contains(text[i+1:i+1+j], "\n") {
				addSpan(schema.TranslationPartCode, text[i+1:i+1+j])
				i += j + 2
				continue
			}
		case !inSpoiler && strings.HasPrefix(text[i:], "||"):
			if j := strings.Index(text[i+2:], "||"); j > 0 && strings.TrimSpace(text[i+2:i+2+j]) != "" {
				flush()
				out = append(out, piece{kind: schema.TranslationPartSpoiler, inner: p.inline(text[i+2:i+2+j], true)})
				i += j + 4
				continue
			}
		case strings.HasPrefix(text[i:], "***"):
			i += 3
			continue
		case strings.HasPrefix(text[i:], "**") || strings.HasPrefix(text[i:], "~~"):
			i += 2
			continue
		case (c == 'h' || c == 'H') && !wordBefore(text, i):
			if n := linkAt(text[i:]); n > 0 {
				addSpan(schema.TranslationPartLink, text[i:i+n])
				i += n
				continue
			}
		case c == '@' && (!wordBefore(text, i) || strings.HasSuffix(b.String(), placeholderClose)):
			if n := mentionAt(text[i:]); n > 0 {
				addSpan(schema.TranslationPartMention, text[i:i+n])
				i += n
				continue
			}
		case c == ':' && !wordBefore(text, i):
			if n := emojiAt(text[i:]); n > 0 {
				addSpan(schema.TranslationPartEmoji, text[i:i+n])
				i += n
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	flush()
	return out
}

func (p *Parsed) addSegment(text string, spans []span) piece {
	send := false
	for _, r := range placeholderRE.ReplaceAllString(text, "") {
		if unicode.IsLetter(r) {
			send = true
			break
		}
	}
	p.segments = append(p.segments, segment{text: text, spans: spans, send: send})
	return piece{kind: schema.TranslationPartText, seg: len(p.segments) - 1}
}

// wordBefore reports whether the character before text[i] is a letter, a
// digit or an underscore: then a scheme, an @ or a : there is the middle of
// a word.
func wordBefore(text string, i int) bool {
	if i == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

var (
	linkRE    = regexp.MustCompile(`^(?i:https?)://[^\s<>"\]]+`)
	mentionRE = regexp.MustCompile(`^@[A-Za-z0-9_][A-Za-z0-9_.-]*`)
	emojiRE   = regexp.MustCompile(`^:[a-z0-9_+-]{1,64}:`)
)

// linkAt is the length of the link at the start of s, trimmed as the web
// client trims it (web/src/linkify.ts), or 0.
func linkAt(s string) int {
	m := linkRE.FindString(s)
	if m == "" {
		return 0
	}
	opens := map[byte]byte{')': '(', ']': '[', '}': '{'}
	end := len(m)
	for end > 0 {
		ch := m[end-1]
		if strings.IndexByte(".,;:!?'*", ch) >= 0 {
			end--
			continue
		}
		if o, ok := opens[ch]; ok && strings.Count(m[:end], string(ch)) > strings.Count(m[:end], string(o)) {
			end--
			continue
		}
		break
	}
	if end <= len("http://") {
		return 0
	}
	return end
}

// mentionAt is the length of an @mention at the start of s, or 0.
func mentionAt(s string) int {
	m := mentionRE.FindString(s)
	return len(strings.TrimRight(m, ".-"))
}

// emojiAt is the length of a :custom: emoji at the start of s, or 0.
func emojiAt(s string) int { return len(emojiRE.FindString(s)) }

// cut splits text into units of at most maxChars characters (0: one unit),
// at whitespace where it can, and never inside a placeholder.
func cut(text string, maxChars int) (units, seps []string) {
	if maxChars <= 0 || utf8.RuneCountInString(text) <= maxChars {
		return []string{text}, nil
	}
	rest := text
	for utf8.RuneCountInString(rest) > maxChars {
		limit := byteIndexOfRune(rest, maxChars)
		if k := strings.LastIndexFunc(rest[:limit], unicode.IsSpace); k > 0 {
			start := k
			for start > 0 {
				r, size := utf8.DecodeLastRuneInString(rest[:start])
				if !unicode.IsSpace(r) {
					break
				}
				start -= size
			}
			end := k
			for end < len(rest) {
				r, size := utf8.DecodeRuneInString(rest[end:])
				if !unicode.IsSpace(r) {
					break
				}
				end += size
			}
			if start > 0 {
				units = append(units, rest[:start])
				seps = append(seps, rest[start:end])
				rest = rest[end:]
				continue
			}
		}
		// No whitespace: a hard cut, moved back before a placeholder it
		// would split.
		at := limit
		if o := strings.LastIndex(rest[:at], placeholderOpen); o >= 0 && !strings.Contains(rest[o:at], placeholderClose) && o > 0 {
			at = o
		}
		units = append(units, rest[:at])
		seps = append(seps, "")
		rest = rest[at:]
	}
	return append(units, rest), seps
}

func byteIndexOfRune(s string, n int) int {
	i := 0
	for k := range s {
		if i == n {
			return k
		}
		i++
	}
	return len(s)
}

// NoText reports whether nothing of the body would be sent: no prose is
// left once code, links, mentions and emoji are set aside (design §3, no_text).
func (p Parsed) NoText() bool { return len(p.units) == 0 }

// Units are the strings sent to Translate, in order; Assemble takes one
// output per unit.
func (p Parsed) Units() []string { return append([]string(nil), p.units...) }

// Prose is what Detect is given: the sent prose, placeholders removed, one
// segment a line, at most maxChars characters (0: all of it).
func (p Parsed) Prose(maxChars int) string {
	var parts []string
	for _, s := range p.segments {
		if s.send {
			parts = append(parts, strings.TrimSpace(placeholderRE.ReplaceAllString(s.text, " ")))
		}
	}
	prose := strings.Join(parts, "\n")
	if maxChars > 0 && utf8.RuneCountInString(prose) > maxChars {
		prose = prose[:byteIndexOfRune(prose, maxChars)]
	}
	return prose
}

// Letters counts the letters of the sent prose (design §3, the auto
// threshold's length).
func (p Parsed) Letters() int {
	n := 0
	for _, s := range p.segments {
		if !s.send {
			continue
		}
		for _, r := range placeholderRE.ReplaceAllString(s.text, "") {
			if unicode.IsLetter(r) {
				n++
			}
		}
	}
	return n
}

// Assemble rebuilds the body as parts from one translated output per unit.
// A placeholder that does not come back exactly once is ErrMarkupLost.
func (p Parsed) Assemble(outputs []string) ([]schema.TranslationPartV1, error) {
	if len(outputs) != len(p.units) {
		return nil, ErrMarkupLost
	}
	// A segment's units are consecutive; n counts the units of the current
	// one, so the separator after unit n is seps[n].
	translated := make(map[int]string, len(p.segments))
	var b strings.Builder
	n := 0
	for i, out := range outputs {
		seg := p.unitSeg[i]
		b.WriteString(out)
		if i+1 < len(outputs) && p.unitSeg[i+1] == seg {
			if seps := p.segments[seg].seps; n < len(seps) {
				b.WriteString(seps[n])
			}
			n++
			continue
		}
		translated[seg] = b.String()
		b.Reset()
		n = 0
	}
	var parts []schema.TranslationPartV1
	for _, pc := range p.pieces {
		switch pc.kind {
		case schema.TranslationPartText:
			sp, err := p.segmentParts(pc.seg, translated)
			if err != nil {
				return nil, err
			}
			parts = appendParts(parts, sp...)
		case schema.TranslationPartSpoiler:
			var inner []schema.TranslationPartV1
			for _, ipc := range pc.inner {
				sp, err := p.segmentParts(ipc.seg, translated)
				if err != nil {
					return nil, err
				}
				inner = appendParts(inner, sp...)
			}
			if len(inner) == 0 {
				return nil, ErrMarkupLost
			}
			sps := make([]schema.TranslationSpoilerPartV1, len(inner))
			for i, ip := range inner {
				sps[i] = schema.TranslationSpoilerPartV1{Kind: ip.Kind, Text: ip.Text}
			}
			parts = append(parts, schema.TranslationPartV1{Kind: schema.TranslationPartSpoiler, Parts: sps})
		default:
			parts = append(parts, schema.TranslationPartV1{Kind: pc.kind, Text: pc.text})
		}
	}
	if len(parts) == 0 {
		return nil, ErrMarkupLost
	}
	return parts, nil
}

// segmentParts is one segment as parts: its translation when it was sent,
// its own text when it was not.
func (p Parsed) segmentParts(i int, translated map[int]string) ([]schema.TranslationPartV1, error) {
	s := p.segments[i]
	text := s.text
	if s.send {
		var ok bool
		if text, ok = translated[i]; !ok {
			return nil, ErrMarkupLost
		}
	}
	seen := make([]int, len(s.spans))
	var parts []schema.TranslationPartV1
	at := 0
	for _, m := range placeholderRE.FindAllStringSubmatchIndex(text, -1) {
		n, err := strconv.Atoi(text[m[2]:m[3]])
		if err != nil || n >= len(s.spans) {
			return nil, ErrMarkupLost
		}
		seen[n]++
		parts = appendParts(parts, schema.TranslationPartV1{Kind: schema.TranslationPartText, Text: text[at:m[0]]})
		parts = appendParts(parts, schema.TranslationPartV1{Kind: s.spans[n].kind, Text: s.spans[n].text})
		at = m[1]
	}
	parts = appendParts(parts, schema.TranslationPartV1{Kind: schema.TranslationPartText, Text: text[at:]})
	for _, c := range seen {
		if c != 1 {
			return nil, ErrMarkupLost
		}
	}
	// A bracket left in the text that the original prose did not hold is a
	// placeholder the provider broke: whatever it stood for is lost.
	original := placeholderRE.ReplaceAllString(s.text, "")
	for _, pt := range parts {
		if pt.Kind != schema.TranslationPartText {
			continue
		}
		for _, bracket := range []string{placeholderOpen, placeholderClose} {
			if strings.Contains(pt.Text, bracket) && !strings.Contains(original, bracket) {
				return nil, ErrMarkupLost
			}
		}
	}
	return parts, nil
}

// appendParts appends ps to parts, dropping empty text and joining adjacent
// text parts.
func appendParts(parts []schema.TranslationPartV1, ps ...schema.TranslationPartV1) []schema.TranslationPartV1 {
	for _, pt := range ps {
		if pt.Kind == schema.TranslationPartText {
			if pt.Text == "" {
				continue
			}
			if n := len(parts); n > 0 && parts[n-1].Kind == schema.TranslationPartText {
				parts[n-1].Text += pt.Text
				continue
			}
		}
		parts = append(parts, pt)
	}
	return parts
}
