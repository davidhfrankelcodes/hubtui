// Package dockerfile reads the images a Dockerfile uses: those of FROM and
// of COPY --from. It knows nothing about registries; it only finds what the
// file says and where, so that an image can be replaced without touching
// any other byte.
package dockerfile

import (
	"bytes"
	"regexp"
	"strings"
)

// Ref is one image reference: a FROM, or a COPY --from that names an image.
type Ref struct {
	// Line is the 1-based line the image reference is on.
	Line int
	// Image is the reference as written, before any build-arg expansion.
	Image string
	// Resolved is Image with build args at their defaults; empty when
	// Problem says why they are only known at build time.
	Resolved string
	Problem  string
	// Platform is the --platform flag's value as written; empty without one.
	Platform string
	// Stage is the AS name of the stage the reference is in; empty when the
	// stage is unnamed.
	Stage string
	// IsStage means a FROM continues an earlier stage, not an image.
	IsStage bool
	// Start and End are Image's byte offsets in the source. Start is -1
	// when the reference is split across a line continuation and cannot be
	// replaced as one span.
	Start, End int

	uses      []use
	arg       arg  // the declaration behind uses[0]
	argShared bool // something else mentions it too
}

// heredocRE finds heredoc openers such as <<EOF, <<-EOF and <<"EOF".
var heredocRE = regexp.MustCompile(`<<(-?)(["']?)([A-Za-z_][A-Za-z0-9_]*)(["']?)`)

// Parse returns the file's image references in order. A COPY --from that
// names a build stage is left out.
//
// It follows the parts of the Dockerfile grammar that decide where an
// instruction starts: the escape parser directive, line continuations,
// comment lines (also inside continuations) and heredoc bodies, whose
// lines are script, never instructions.
func Parse(src []byte) []Ref {
	lines := splitLines(src)
	escape := escapeDirective(lines)

	var refs []Ref
	args := map[string]arg{}
	stages := map[string]bool{}
	stage, started := "", false
	for i := 0; i < len(lines); {
		first := i
		text := lines[i].text
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}

		// Join continuation lines, remembering where each logical byte
		// came from so the image can be mapped back to the file.
		var logical []byte
		var offsets []int
		for {
			body := lines[i].text
			end := len(strings.TrimRight(body, " \t"))
			cont := end > 0 && body[end-1] == escape
			if cont {
				end--
			}
			for j := 0; j < end; j++ {
				logical = append(logical, body[j])
				offsets = append(offsets, lines[i].start+j)
			}
			i++
			if !cont {
				break
			}
			// Comment and blank lines inside a continuation are dropped.
			for i < len(lines) {
				t := strings.TrimSpace(lines[i].text)
				if t != "" && !strings.HasPrefix(t, "#") {
					break
				}
				i++
			}
			if i >= len(lines) {
				break
			}
		}

		words := fields(string(logical))
		var instruction string
		if len(words) > 0 {
			instruction = strings.ToUpper(words[0].text)
		}
		switch instruction {
		case "ARG":
			if !started {
				declare(args, words[1:], offsets)
			}
		case "FROM":
			started = true
			if r, ok := parseFrom(words[1:], offsets); ok {
				r.Line = lineOf(lines, first, r.at)
				r.resolve(args, lines)
				r.IsStage = r.Problem == "" && stages[strings.ToLower(r.Resolved)]
				stage = r.Stage
				if stage != "" {
					stages[strings.ToLower(stage)] = true
				}
				refs = append(refs, r.Ref)
			}
		case "COPY":
			if r, ok := parseCopy(words[1:], offsets); ok && !stages[strings.ToLower(r.Image)] {
				r.Line, r.Stage = lineOf(lines, first, r.at), stage
				if strings.Contains(r.Image, "$") {
					// Docker does not expand variables here.
					r.Problem = "COPY --from cannot use a build arg"
				} else {
					r.Resolved = r.Image
				}
				refs = append(refs, r.Ref)
			}
		}
		i = skipHeredocs(string(logical), lines, i)
	}
	return refs
}

type line struct {
	text  string // without the line ending
	start int    // byte offset of text in the source
}

// splitLines keeps \r out of the text so CRLF files parse like LF files,
// while offsets still point into the original bytes.
func splitLines(src []byte) []line {
	var lines []line
	start := 0
	for start <= len(src) {
		end := bytes.IndexByte(src[start:], '\n')
		next := 0
		if end < 0 {
			end = len(src)
			next = len(src) + 1
		} else {
			end += start
			next = end + 1
		}
		text := string(src[start:end])
		text = strings.TrimSuffix(text, "\r")
		lines = append(lines, line{text: text, start: start})
		start = next
	}
	return lines
}

// escapeDirective reads "# escape=`" from the parser directives, which
// must come before anything else in the file.
func escapeDirective(lines []line) byte {
	for _, l := range lines {
		t := strings.TrimSpace(l.text)
		if !strings.HasPrefix(t, "#") {
			break
		}
		key, value, ok := strings.Cut(strings.TrimSpace(t[1:]), "=")
		if !ok {
			break
		}
		if strings.EqualFold(strings.TrimSpace(key), "escape") {
			if v := strings.TrimSpace(value); v == "`" {
				return '`'
			}
			return '\\'
		}
	}
	return '\\'
}

// found is a Ref with the source offset it begins at, which is known even
// when Start is not.
type found struct {
	Ref
	at int
}

func parseFrom(rest []word, offsets []int) (found, bool) {
	var f found
	for len(rest) > 0 && strings.HasPrefix(rest[0].text, "--") {
		if v, ok := strings.CutPrefix(rest[0].text, "--platform="); ok {
			f.Platform = v
		}
		rest = rest[1:]
	}
	if len(rest) == 0 {
		// FROM with no image; docker rejects it, so there is nothing to check.
		return found{}, false
	}
	img := rest[0]
	f.Image, f.at = img.text, offsets[img.start]
	if len(rest) >= 3 && strings.EqualFold(rest[1].text, "AS") {
		f.Stage = rest[2].text
	}
	f.Start, f.End = span(offsets, img.start, img.end)
	return f, true
}

// parseCopy reads COPY's --from, unless it is a stage number.
func parseCopy(rest []word, offsets []int) (found, bool) {
	for _, w := range rest {
		if !strings.HasPrefix(w.text, "--") {
			break
		}
		image, ok := strings.CutPrefix(w.text, "--from=")
		if !ok {
			continue
		}
		start, end := w.end-len(image), w.end
		if n := len(image); n >= 2 && (image[0] == '"' || image[0] == '\'') && image[n-1] == image[0] {
			image, start, end = image[1:n-1], start+1, end-1
		}
		if strings.Trim(image, "0123456789") == "" {
			return found{}, false
		}
		f := found{at: offsets[start]}
		f.Image = image
		f.Start, f.End = span(offsets, start, end)
		return f, true
	}
	return found{}, false
}

func (f *found) resolve(args map[string]arg, lines []line) {
	if !strings.Contains(f.Image, "$") {
		f.Resolved = f.Image
		return
	}
	resolved, uses, err := expand(f.Image, args)
	if err != nil {
		f.Problem = err.Error()
		return
	}
	f.Resolved, f.uses = resolved, uses
	f.arg = args[uses[0].name]
	// The declaration and this use are the only two mentions expected.
	f.argShared = mentions(lines, uses[0].name) > 2
}

func lineOf(lines []line, from, offset int) int {
	for i := from; i < len(lines); i++ {
		if i+1 == len(lines) || lines[i+1].start > offset {
			return i + 1
		}
	}
	return len(lines)
}

type word struct {
	text       string
	start, end int // in the logical line
}

func fields(s string) []word {
	var out []word
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		if i > start {
			out = append(out, word{s[start:i], start, i})
		}
	}
	return out
}

// skipHeredocs moves past the bodies of any heredocs the instruction
// opens, in order; each body ends at a line holding only its word (after
// leading tabs, for <<-).
func skipHeredocs(logical string, lines []line, i int) int {
	if strings.HasPrefix(strings.TrimSpace(logical), "#") {
		return i
	}
	for _, m := range heredocRE.FindAllStringSubmatch(logical, -1) {
		if m[2] != m[4] {
			continue // mismatched quotes: not a heredoc opener
		}
		stripTabs, word := m[1] == "-", m[3]
		for i < len(lines) {
			t := lines[i].text
			if stripTabs {
				t = strings.TrimLeft(t, "\t")
			}
			i++
			if t == word {
				break
			}
		}
	}
	return i
}
