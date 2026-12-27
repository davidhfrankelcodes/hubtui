package compose

import (
	"bytes"
	"fmt"
	"strings"
)

// This is not a YAML parser. It follows just enough of the grammar to know
// which key each block-style line belongs to: indentation, sequences, and
// the values whose contents only look like keys (block scalars, multi-line
// strings and flow collections). A YAML library would not help: --write
// needs exact byte offsets, and re-encoding would lose the file's layout.

type kind int

const (
	kindEmpty kind = iota // nothing on the line: null, or a nested block
	kindPlain
	kindQuoted
	kindAlias
	kindFlow
	kindBlock
)

// value is what follows a key or a sequence dash.
type value struct {
	kind   kind
	anchor string
	tagged bool
	// multi means the value continues past its first line.
	multi bool
	// text is the value as written, without quotes; src[start:end].
	text       string
	start, end int
	line       int // 1-based
}

// readable reports whether text is exactly the value's string, so it can
// be used and replaced as is.
func (v value) readable() bool {
	switch v.kind {
	case kindPlain:
		return !v.tagged && !v.multi
	case kindQuoted:
		return !v.tagged && !v.multi && !strings.ContainsAny(v.text, `\'"`) &&
			strings.TrimSpace(v.text) == v.text
	}
	return false
}

func (v value) isNull() bool {
	switch v.kind {
	case kindPlain:
		return v.text == "~" || strings.EqualFold(v.text, "null")
	case kindFlow:
		return strings.Join(strings.Fields(v.text), "") == "{}"
	}
	return false
}

func (v value) firstLine() string {
	first, _, _ := strings.Cut(v.text, "\n")
	return strings.TrimSpace(first)
}

// seqKey stands for a sequence item in a path. Real keys cannot be
// confused with it where it matters: only x- and services paths are used.
const seqKey = "-"

type visitor interface {
	node(path []string, v value) error
	reset() // a new YAML document starts
}

type level struct {
	col int
	key string
}

type scanner struct {
	src   []byte
	lines []span // without line endings
	stack []level
	v     visitor
}

type span struct{ start, end int }

func scan(src []byte, v visitor) error {
	s := &scanner{src: src, v: v}
	start := 0
	if bytes.HasPrefix(src, []byte("\ufeff")) {
		start = 3
	}
	for start <= len(src) {
		end, next := len(src), len(src)+1
		if i := bytes.IndexByte(src[start:], '\n'); i >= 0 {
			end, next = start+i, start+i+1
		}
		if end > start && src[end-1] == '\r' {
			end--
		}
		s.lines = append(s.lines, span{start, end})
		start = next
	}

	for i := 0; i < len(s.lines); {
		next, err := s.scanLine(i)
		if err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
		i = next
	}
	return nil
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' }

// skipSpace returns the first position in [pos, end) that is not blank.
func (s *scanner) skipSpace(pos, end int) int {
	for pos < end && isSpace(s.src[pos]) {
		pos++
	}
	return pos
}

// ends reports whether pos is the line's end or starts its comment.
func (s *scanner) ends(pos, end int) bool {
	return pos >= end || s.src[pos] == '#' && (pos == 0 || s.src[pos-1] == '\n' || isSpace(s.src[pos-1]))
}

// indent returns the line's indentation and whether it has any content;
// a comment counts as content.
func (s *scanner) indent(i int) (int, bool) {
	l := s.lines[i]
	pos := l.start
	for pos < l.end && s.src[pos] == ' ' {
		pos++
	}
	return pos - l.start, s.skipSpace(pos, l.end) < l.end
}

func (s *scanner) isMarker(i int) bool {
	l := s.lines[i]
	text := s.src[l.start:l.end]
	return (bytes.HasPrefix(text, []byte("---")) || bytes.HasPrefix(text, []byte("..."))) &&
		(len(text) == 3 || isSpace(text[3]))
}

// scanLine reads the node that starts on line i and returns the line after
// it.
func (s *scanner) scanLine(i int) (int, error) {
	l := s.lines[i]
	col, content := s.indent(i)
	pos := l.start + col
	switch {
	case !content || s.src[pos] == '#' || col == 0 && s.src[pos] == '%':
		return i + 1, nil
	case s.src[pos] == '\t':
		if s.src[s.skipSpace(pos, l.end)] == '#' {
			return i + 1, nil
		}
		return 0, fmt.Errorf("indented with a tab")
	case s.isMarker(i):
		if !s.ends(s.skipSpace(l.start+3, l.end), l.end) {
			return 0, fmt.Errorf("content on a document marker line")
		}
		s.stack = nil
		s.v.reset()
		return i + 1, nil
	}

	limit := -1 // the column that ends a value continuing on later lines
	inSeq := false
	for s.src[pos] == '-' && (pos+1 == l.end || isSpace(s.src[pos+1])) {
		col = pos - l.start
		for n := len(s.stack); n > 0; n = len(s.stack) {
			// A sequence may sit at its key's own column.
			if top := s.stack[n-1]; top.col < col || top.col == col && top.key != seqKey {
				break
			}
			s.stack = s.stack[:n-1]
		}
		s.stack = append(s.stack, level{col, seqKey})
		limit, inSeq = col, true
		pos = s.skipSpace(pos+1, l.end)
		if s.ends(pos, l.end) {
			return i + 1, nil
		}
	}
	col = pos - l.start

	key, after, ok, err := s.key(pos, l.end)
	if err != nil {
		return 0, err
	}
	if ok || !inSeq {
		for n := len(s.stack); n > 0 && s.stack[n-1].col >= col; n = len(s.stack) {
			s.stack = s.stack[:n-1]
		}
	}
	if ok {
		s.stack = append(s.stack, level{col, key})
		limit, pos = col, after
	} else if !inSeq && len(s.stack) > 0 {
		limit = s.stack[len(s.stack)-1].col
	}

	v, next, err := s.value(i, pos, limit)
	if err != nil {
		return 0, err
	}
	path := make([]string, len(s.stack))
	for j, lv := range s.stack {
		path[j] = lv.key
	}
	return next, s.v.node(path, v)
}

// key reads "key:" at pos and returns the position after the colon.
func (s *scanner) key(pos, end int) (string, int, bool, error) {
	if s.src[pos] == '?' && (pos+1 == end || isSpace(s.src[pos+1])) {
		return "", 0, false, fmt.Errorf("explicit ? keys are not supported")
	}
	// An anchor before a key names the key, which nothing here needs.
	_, pos = s.properties(pos, end)
	if pos >= end {
		return "", 0, false, nil
	}
	colon := func(p int) bool { return p < end && s.src[p] == ':' && (p+1 == end || isSpace(s.src[p+1])) }
	switch s.src[pos] {
	case '[', '{', '|', '>':
		return "", 0, false, nil
	case '"', '\'':
		stop, ok := s.closeQuote(pos, end)
		if !ok {
			return "", 0, false, nil
		}
		if p := s.skipSpace(stop+1, end); colon(p) {
			return string(s.src[pos+1 : stop]), p + 1, true, nil
		}
		return "", 0, false, nil
	}
	for p := pos; p < end && !s.ends(p, end); p++ {
		if colon(p) {
			return strings.TrimRight(string(s.src[pos:p]), " \t"), p + 1, true, nil
		}
	}
	return "", 0, false, nil
}

// properties reads the anchor and tag before a value.
func (s *scanner) properties(pos, end int) (value, int) {
	var v value
	for pos = s.skipSpace(pos, end); pos < end && (s.src[pos] == '&' || s.src[pos] == '!'); pos = s.skipSpace(pos, end) {
		start := pos
		for pos < end && !isSpace(s.src[pos]) {
			pos++
		}
		if s.src[start] == '&' {
			v.anchor = string(s.src[start+1 : pos])
		} else {
			v.tagged = true
		}
	}
	return v, pos
}

// closeQuote returns the position of the quote closing the one at pos.
func (s *scanner) closeQuote(pos, end int) (int, bool) {
	q := s.src[pos]
	for p := pos + 1; p < end; p++ {
		switch {
		case s.src[p] == '\\' && q == '"':
			p++
		case s.src[p] != q:
		case q == '\'' && p+1 < end && s.src[p+1] == q:
			p++ // '' is an escaped quote
		default:
			return p, true
		}
	}
	return 0, false
}

// value reads the value at pos on line i and returns the line after it.
// Lines indented deeper than limit belong to it.
func (s *scanner) value(i, pos, limit int) (value, int, error) {
	l := s.lines[i]
	v, pos := s.properties(pos, l.end)
	v.line = i + 1
	if s.ends(pos, l.end) {
		return v, i + 1, nil
	}

	set := func(k kind, start, end int) {
		v.kind, v.start, v.end, v.text = k, start, end, string(s.src[start:end])
	}
	switch s.src[pos] {
	case '"', '\'':
		stop, ok := s.closeQuote(pos, len(s.src))
		if !ok {
			return v, 0, fmt.Errorf("unclosed quote")
		}
		set(kindQuoted, pos+1, stop)
		last := s.lineOf(stop, i)
		v.multi = last > i
		return v, last + 1, nil
	case '[', '{':
		stop, ok := s.closeFlow(pos)
		if !ok {
			return v, 0, fmt.Errorf("unclosed %c", s.src[pos])
		}
		set(kindFlow, pos, stop+1)
		return v, s.lineOf(stop, i) + 1, nil
	case '|', '>':
		set(kindBlock, pos, l.end)
		next, _ := s.skipDeeper(i+1, limit)
		return v, next, nil
	}

	end := pos
	for end < l.end && !s.ends(end, l.end) {
		end++
	}
	for isSpace(s.src[end-1]) {
		end--
	}
	k := kindPlain
	if s.src[pos] == '*' {
		k = kindAlias
	}
	set(k, pos, end)
	var next int
	next, v.multi = s.skipDeeper(i+1, limit)
	return v, next, nil
}

func (s *scanner) lineOf(pos, from int) int {
	for from+1 < len(s.lines) && s.lines[from+1].start <= pos {
		from++
	}
	return from
}

// skipDeeper returns the first line from i on that is not indented past
// limit, and whether it passed anything but blank lines and comments.
func (s *scanner) skipDeeper(i, limit int) (int, bool) {
	passed := false
	for ; i < len(s.lines); i++ {
		col, content := s.indent(i)
		if !content {
			continue
		}
		if col <= limit || s.isMarker(i) {
			break
		}
		if s.src[s.lines[i].start+col] != '#' {
			passed = true
		}
	}
	return i, passed
}

// closeFlow returns the position of the bracket closing the one at pos.
func (s *scanner) closeFlow(pos int) (int, bool) {
	depth := 0
	// A quote opens a string only where a value can start; elsewhere, as in
	// [don't], it is an ordinary character.
	canQuote := false
	for p := pos; p < len(s.src); p++ {
		switch b := s.src[p]; {
		case b == '[' || b == '{':
			depth++
			canQuote = true
		case b == ']' || b == '}':
			depth--
			if depth == 0 {
				return p, true
			}
			canQuote = false
		case b == ',':
			canQuote = true
		case b == ':':
			next := p + 1
			canQuote = next < len(s.src) && (isSpace(s.src[next]) || s.src[next] == '\n' || s.src[next] == '\r') || s.src[p-1] == '"' || s.src[p-1] == '\''
		case isSpace(b) || b == '\n' || b == '\r':
		case (b == '"' || b == '\'') && canQuote:
			stop, ok := s.closeQuote(p, len(s.src))
			if !ok {
				return 0, false
			}
			p, canQuote = stop, false
		case b == '#' && (isSpace(s.src[p-1]) || s.src[p-1] == '\n'):
			for p+1 < len(s.src) && s.src[p+1] != '\n' {
				p++
			}
		default:
			canQuote = false
		}
	}
	return 0, false
}
