// Package compose finds the image references in a Compose file. It knows
// nothing about registries; it only finds what the file says and where, so
// that a reference can be replaced without touching any other byte.
package compose

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Image is one image reference of a Compose file.
type Image struct {
	// Line is the 1-based line the reference is on.
	Line int
	// Image is the reference as written, before variable interpolation.
	Image string
	// Platform is the service's platform as written; empty without one.
	Platform string
	// Service is the service's name, or the key of the x- template that
	// holds the image for services to merge.
	Service string
	// Built means the file builds this image itself, so the reference names
	// the result rather than something to pull.
	Built bool
	// Problem says why the reference could not be read; empty when it was.
	Problem string
	// Start and End are Image's byte offsets in the source. Start is -1
	// when Problem is set.
	Start, End int
}

// ErrNoServices means the file is YAML but not a Compose file.
var ErrNoServices = errors.New("no services section; not a compose file?")

const (
	problemValue    = "not a plain one-line value"
	problemPlatform = "its platform is not a plain one-line value"
	problemFlow     = "written as an inline {...} mapping"
	problemMerge    = "merged from an alias that could not be read"
	problemAlias    = "an alias that could not be read"
)

// Parse returns the file's image references in order: those of services,
// and those of anchored x- templates that services merge.
//
// It reads the block-style YAML people write Compose files in. Images it
// can see but not read safely come back with a Problem, and a file it
// cannot follow at all is an error, so nothing is missed silently.
func Parse(src []byte) ([]Image, error) {
	c := collector{}
	c.reset()
	if err := scan(src, &c); err != nil {
		return nil, err
	}
	if !c.isCompose {
		return nil, ErrNoServices
	}
	return c.images(), nil
}

// holder is a mapping that can carry a service's keys: a service, or an
// anchored mapping under an x- key.
type holder struct {
	name    string
	line    int
	problem string // the mapping itself could not be read

	image    *value // its own image; nil without one
	platform *value
	built    bool

	// What merges (<<) bring in. YAML defines anchors before their use, so
	// these are copied when the merge is seen.
	inheritedImage    string
	inheritedPlatform *value
	hasInherited      bool
	unknownMerge      *value
}

type anchor struct {
	holder *holder
	value  value
}

type collector struct {
	isCompose bool
	all       []*holder

	// Per YAML document.
	holders map[string]*holder
	anchors map[string]anchor
}

func (c *collector) reset() {
	c.holders = map[string]*holder{}
	c.anchors = map[string]anchor{}
}

func pathKey(path []string) string { return strings.Join(path, "\x00") }

// node receives every value of the file with the keys leading to it;
// sequence items appear in the path as seqKey.
func (c *collector) node(path []string, v value) error {
	if len(path) == 0 {
		return errors.New("the file is not a block-style mapping")
	}
	var h *holder
	switch {
	case len(path) == 1 && path[0] == "services":
		c.isCompose = true
		if v.kind != kindEmpty && !v.isNull() {
			return errors.New("services is not a block-style mapping")
		}
	case len(path) == 1 && path[0] == "include":
		c.isCompose = true
	case len(path) == 2 && path[0] == "services":
		h = c.service(path, v)
	case v.anchor != "" && v.kind == kindEmpty && strings.HasPrefix(path[0], "x-"):
		h = &holder{name: path[len(path)-1], line: v.line}
	}
	if h != nil {
		c.holders[pathKey(path)] = h
		c.all = append(c.all, h)
	}
	if v.anchor != "" {
		c.anchors[v.anchor] = anchor{holder: h, value: v}
	}
	if len(path) < 2 {
		return nil
	}

	key, parent := path[len(path)-1], path[:len(path)-1]
	if key == seqKey && path[len(path)-2] == "<<" {
		key, parent = "<<", parent[:len(parent)-1]
	}
	if in := c.holders[pathKey(parent)]; in != nil {
		c.field(in, key, v)
	}
	return nil
}

func (c *collector) service(path []string, v value) *holder {
	h := &holder{name: path[1], line: v.line}
	switch {
	case path[1] == "<<":
		// Whole services merged in from elsewhere.
		h.unknownMerge = &v
	case v.kind == kindAlias:
		c.merge(h, v)
	case v.kind != kindEmpty && !v.isNull():
		h.problem = problemFlow
	}
	return h
}

func (c *collector) field(h *holder, key string, v value) {
	switch key {
	case "image":
		if v = c.resolve(v); !v.isNull() {
			h.image = &v
		}
	case "platform":
		if v = c.resolve(v); !v.isNull() {
			h.platform = &v
		}
	case "build":
		h.built = h.built || !v.isNull()
	case "<<":
		if v.kind != kindEmpty { // empty: a block sequence of aliases follows
			c.merge(h, v)
		}
	}
}

var aliasRE = regexp.MustCompile(`\*([^\s,\[\]{}]+)`)

func (c *collector) merge(h *holder, v value) {
	names := aliasRE.FindAllStringSubmatch(v.text, -1)
	if len(names) == 0 {
		h.unknownMerge = &v
	}
	for _, m := range names {
		from := c.anchors[m[1]].holder
		if from == nil {
			h.unknownMerge = &v
			continue
		}
		h.built = h.built || from.built
		if from.unknownMerge != nil {
			h.unknownMerge = &v
		}
		if !h.hasInherited && (from.image != nil || from.hasInherited) {
			h.hasInherited = true
			h.inheritedImage = from.inheritedImage
			if from.image != nil {
				h.inheritedImage = from.image.text
			}
		}
		if h.inheritedPlatform == nil {
			h.inheritedPlatform = cmp.Or(from.platform, from.inheritedPlatform)
		}
	}
}

// resolve follows an alias to the scalar it names, which is where the text
// to replace is.
func (c *collector) resolve(v value) value {
	if v.kind != kindAlias {
		return v
	}
	if a, ok := c.anchors[strings.TrimPrefix(v.text, "*")]; ok && a.value.readable() {
		return a.value
	}
	return v
}

func (c *collector) images() []Image {
	var out []Image
	built := map[string]bool{}
	seen := map[int]bool{}
	for _, h := range c.all {
		img, ok := h.toImage()
		switch {
		case ok && img.Built && img.Problem == "":
			built[img.Image] = true
		case !ok && h.built && h.inheritedImage != "":
			built[h.inheritedImage] = true
		}
		// Several services can alias one image; it is one place to edit.
		if !ok || img.Start >= 0 && seen[img.Start] {
			continue
		}
		seen[img.Start] = true
		out = append(out, img)
	}
	// A service can run an image that another service builds.
	for i := range out {
		out[i].Built = out[i].Built || built[out[i].Image]
	}
	slices.SortStableFunc(out, func(a, b Image) int { return cmp.Compare(a.Line, b.Line) })
	return out
}

func (h *holder) toImage() (Image, bool) {
	img := Image{Service: h.name, Line: h.line, Built: h.built, Start: -1}
	if h.problem != "" {
		img.Problem = h.problem
		return img, true
	}
	if h.image == nil {
		if h.built || h.hasInherited || h.unknownMerge == nil {
			return Image{}, false // nothing to pull, or reported where it is defined
		}
		img.Line, img.Image, img.Problem = h.unknownMerge.line, h.unknownMerge.firstLine(), problemMerge
		return img, true
	}

	v := *h.image
	img.Line, img.Image = v.line, v.firstLine()
	switch {
	case v.kind == kindAlias:
		img.Problem = problemAlias
		return img, true
	case !v.readable():
		img.Problem = problemValue
		return img, true
	}
	if p := cmp.Or(h.platform, h.inheritedPlatform); p != nil {
		if !p.readable() {
			img.Problem = problemPlatform
			return img, true
		}
		img.Platform = p.text
	}
	img.Start, img.End = v.start, v.end
	return img, true
}
