package dockerfile

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/davidhfrankelcodes/hubtui/internal/textedit"
)

// arg is a build arg declared before the first FROM, the only ones FROM
// lines can use.
type arg struct {
	set     bool   // it has a default
	problem string // why the default could not be read
	value   string // the default, with earlier args expanded
	// Byte offsets of a default written literally; start is -1 otherwise.
	start, end int
}

// use is one variable in an image reference.
type use struct {
	name       string
	start, end int  // in the reference as written
	fallback   bool // the value came from ${name:-fallback}
}

var varRE = regexp.MustCompile(`\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?-)([^${}]*))?\})`)

// expand replaces the variables of s with the defaults of args. An error
// says why the value is only known at build time.
func expand(s string, args map[string]arg) (string, []use, error) {
	if strings.Contains(s, `\`) {
		return "", nil, errors.New("uses an escape in a build arg expression")
	}
	var out strings.Builder
	var uses []use
	pos := 0
	for _, m := range varRE.FindAllStringSubmatchIndex(s, -1) {
		group := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return s[m[2*i]:m[2*i+1]]
		}
		u := use{name: group(1) + group(2), start: m[0], end: m[1]}
		a, op := args[u.name], group(3)
		value := a.value
		switch {
		case a.problem != "":
			return "", nil, fmt.Errorf("build arg %s %s", u.name, a.problem)
		case op != "" && (!a.set || op == ":-" && a.value == ""):
			value, u.fallback = group(4), true
		case !a.set:
			return "", nil, fmt.Errorf("build arg %s has no default", u.name)
		}
		if strings.Contains(s[pos:m[0]], "$") {
			break
		}
		out.WriteString(s[pos:m[0]])
		out.WriteString(value)
		pos = m[1]
		uses = append(uses, u)
	}
	if strings.Contains(s[pos:], "$") {
		return "", nil, errors.New("uses a build arg expression that is not supported")
	}
	out.WriteString(s[pos:])
	return out.String(), uses, nil
}

// declare records the build args of one ARG instruction.
func declare(args map[string]arg, words []word, offsets []int) {
	for _, w := range words {
		name, text, set := strings.Cut(w.text, "=")
		a := arg{set: set, start: -1}
		if set {
			start, end := w.start+len(name)+1, w.end
			quote := byte(0)
			if n := len(text); n >= 2 && (text[0] == '"' || text[0] == '\'') && text[n-1] == text[0] {
				quote = text[0]
				text, start, end = text[1:n-1], start+1, end-1
			}
			switch {
			case strings.ContainsAny(text, "\"'\\") || quote == '\'' && strings.Contains(text, "$"):
				a.problem = "has a default that is not a plain value"
			case strings.Contains(text, "$"):
				value, _, err := expand(text, args)
				if err != nil {
					a.problem = "has a default that cannot be read: " + err.Error()
				}
				a.value = value
			default:
				a.value = text
				if text != "" {
					a.start, a.end = span(offsets, start, end)
				}
			}
		}
		args[name] = a
	}
}

// span maps a stretch of a logical line to the source; the start is -1
// when a line continuation splits it.
func span(offsets []int, start, end int) (int, int) {
	from, to := offsets[start], offsets[end-1]+1
	if to-from != end-start {
		return -1, 0
	}
	return from, to
}

// Edits returns the changes that make the reference resolve to image, a
// pinned form of Resolved. The error says why it has to be done by hand.
//
// A version in a build arg is changed at the ARG. A digest is never added
// after the variable, because docker ignores the tag of a pinned
// reference: --build-arg would silently stop working.
func (r Ref) Edits(image string) ([]textedit.Edit, error) {
	if r.Start < 0 {
		return nil, errors.New("the image is split across lines")
	}
	if len(r.uses) == 0 {
		return []textedit.Edit{{Start: r.Start, End: r.End, Old: r.Image, New: image}}, nil
	}
	if len(r.uses) > 1 || r.uses[0].fallback {
		return nil, errors.New("the image is not set by a single ARG default")
	}
	u := r.uses[0]

	var edits []textedit.Edit
	written := r.Image
	if name, digest, ok := strings.Cut(r.Image, "@"); ok && u.end <= len(name) {
		// Already pinned here, so the digest stays here.
		var newDigest string
		image, newDigest, _ = strings.Cut(image, "@")
		written = name
		edits = append(edits, textedit.Edit{Start: r.Start + len(name) + 1, End: r.End, Old: digest, New: newDigest})
	}
	prefix, suffix := written[:u.start], written[u.end:]
	if len(image) < len(prefix)+len(suffix) || !strings.HasPrefix(image, prefix) || !strings.HasSuffix(image, suffix) {
		return nil, fmt.Errorf("changing ARG %s alone cannot pin it", u.name)
	}
	value := image[len(prefix) : len(image)-len(suffix)]
	if value == r.arg.value {
		return edits, nil
	}
	if r.arg.start < 0 {
		return nil, fmt.Errorf("the default of ARG %s is not a plain value", u.name)
	}
	if r.argShared {
		return nil, fmt.Errorf("ARG %s is used elsewhere in the file", u.name)
	}
	return append(edits, textedit.Edit{Start: r.arg.start, End: r.arg.end, Old: r.arg.value, New: value}), nil
}

// mentions counts name as a whole word outside comment lines. It counts
// too much rather than too little: strings and scripts are included.
func mentions(lines []line, name string) int {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
	n := 0
	for _, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l.text), "#") {
			n += len(re.FindAllStringIndex(l.text, -1))
		}
	}
	return n
}
