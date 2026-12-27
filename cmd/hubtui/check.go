package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/davidhfrankelcodes/hubtui/internal/compose"
	"github.com/davidhfrankelcodes/hubtui/internal/dockerfile"
	"github.com/davidhfrankelcodes/hubtui/internal/format"
	"github.com/davidhfrankelcodes/hubtui/internal/hub"
	"github.com/davidhfrankelcodes/hubtui/internal/textedit"
)

const checkSynopsis = `Usage: hubtui check [file ...] [--major | --minor] [--write] [--table | --json]

Checks the images in Dockerfiles (FROM and COPY --from, with build args at
their defaults) and Compose files (names ending in .yaml or .yml). Without files it checks ./Dockerfile and ./compose.yaml or
its older names, whichever exist; - reads a Dockerfile from stdin. Each image is reported as ok, outdated (a newer tag in its version
line, as resolve --latest finds), moved (its tag now points elsewhere),
unpinned (no digest) or single-arch (pinned to one platform's image), with
the pinned reference to use instead. Exits 1 when anything needs updating or
could not be checked, so it can gate CI. --write updates the files in place.

`

// Statuses check adds to hub's for images it does not look up.
const (
	statusSkipped = "skipped"
	statusError   = "error"
)

// checkJSON is a public interface for scripts, like the shapes in json.go.
type checkJSON struct {
	File string `json:"file"`
	Line int    `json:"line"`
	// Stage is set for Dockerfiles, Service for Compose files.
	Stage    string `json:"stage"`
	Service  string `json:"service"`
	Platform string `json:"platform"`
	// Image is the reference as written in the file.
	Image string `json:"image"`
	// Resolved is Image with build args at their defaults, which is what
	// was checked; null when it uses none or they have no known value.
	Resolved *string `json:"resolved"`
	Status   string  `json:"status"`
	// Suggested is the pinned reference to use instead; null when the line
	// needs no change or could not be checked.
	Suggested *string `json:"suggested"`
	// Detail says why a line was skipped or failed, or that the answer may
	// be incomplete.
	Detail  string `json:"detail"`
	Partial bool   `json:"partial"`
}

// checkImage is one image reference in a file of either kind.
type checkImage struct {
	line           int
	image          string
	platform       string
	stage, service string
	// resolved is image with build args at their defaults.
	resolved string
	skip     string // why not to look it up; empty to check it
	// edits changes the file to use another image; its error says why that
	// has to be done by hand.
	edits func(image string) ([]textedit.Edit, error)
}

// checkRow is one image reference and what became of it.
type checkRow struct {
	checkJSON
	edits []textedit.Edit
	// byHand says why --write cannot apply Suggested.
	byHand string
}

func (r checkRow) needsChange() bool {
	return r.Suggested != nil || r.Status == statusError
}

type checkFile struct {
	path    string // "-" for stdin
	src     []byte
	images  []checkImage
	rows    []checkRow
	display string
}

func (a *app) runCheck(ctx context.Context, args []string) int {
	fs := a.flagSet("check", checkSynopsis)
	output := addOutputFlags(fs)
	major := fs.Bool("major", false, "suggest newer major versions too (17-alpine to 18-alpine)")
	minor := fs.Bool("minor", false, "keep the minor version too (3.12.1 to 3.12.x, never 3.13)")
	write := fs.Bool("write", false, "update the files in place")
	paths, code, ok := a.parse(fs, args)
	if !ok {
		return code
	}
	asJSON, err := output.json()
	if err != nil {
		return a.usageError(fs, "check: "+err.Error())
	}
	if *major && *minor {
		return a.usageError(fs, "check: --major and --minor cannot be used together")
	}
	if len(paths) == 0 {
		paths = defaultCheckPaths()
	}
	for _, p := range paths {
		if p == "-" && *write {
			return a.usageError(fs, "check: --write cannot update stdin")
		}
	}

	var files []*checkFile
	for _, p := range paths {
		f, err := a.readCheckFile(p)
		if err != nil {
			return a.fail(err)
		}
		files = append(files, f)
	}

	c := checker{ctx: ctx, reg: a.registry, line: hub.LineOptions{CrossMajor: *major, SameMinor: *minor}, seen: map[string]checkOutcome{}}
	partial := false
	for _, f := range files {
		for _, img := range f.images {
			row := c.check(img)
			row.File = f.display
			partial = partial || row.Partial
			f.rows = append(f.rows, row)
		}
	}
	if partial {
		_, _ = fmt.Fprintf(a.stderr, "hubtui: warning: docker hub stopped paging before every tag was seen; a newer one may exist (signing in lifts the limit)\n")
	}

	failed := false
	for _, f := range files {
		if *write {
			if err := a.writeCheckFile(f); err != nil {
				return a.fail(err)
			}
		}
		for _, r := range f.rows {
			if *write {
				failed = failed || r.Status == statusError || r.byHand != ""
			} else {
				failed = failed || r.needsChange()
			}
		}
	}

	var printed int
	if asJSON {
		printed = a.checkJSONOut(files)
	} else {
		printed = a.checkTable(files)
	}
	if printed != exitOK {
		return printed
	}
	if failed {
		return exitError
	}
	return exitOK
}

func (a *app) readCheckFile(path string) (*checkFile, error) {
	if path == "-" {
		src, err := io.ReadAll(a.stdin)
		if err != nil {
			return nil, fmt.Errorf("reading stdin: %w", err)
		}
		return &checkFile{path: path, src: src, images: dockerfileImages(src), display: "stdin"}, nil
	}
	// The error already names the file: "open Dockerfile: no such file".
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := &checkFile{path: path, src: src, display: path}
	if !isComposePath(path) {
		f.images = dockerfileImages(src)
		return f, nil
	}
	if f.images, err = composeImages(src); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return f, nil
}

// defaultCheckPaths is what docker build and docker compose would read in
// the current directory.
func defaultCheckPaths() []string {
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	var paths []string
	if exists("Dockerfile") {
		paths = append(paths, "Dockerfile")
	}
	// Compose uses the first of these it finds.
	for _, p := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		if exists(p) {
			paths = append(paths, p)
			break
		}
	}
	if len(paths) == 0 {
		return []string{"Dockerfile"} // for its "no such file" error
	}
	return paths
}

func isComposePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return true
	}
	return false
}

func dockerfileImages(src []byte) []checkImage {
	var out []checkImage
	for _, r := range dockerfile.Parse(src) {
		img := checkImage{
			line: r.Line, image: r.Image, resolved: r.Resolved, platform: r.Platform, stage: r.Stage,
			skip: r.Problem, edits: r.Edits,
		}
		switch {
		case strings.EqualFold(r.Resolved, "scratch"):
			img.skip = "scratch is not an image"
		case r.IsStage:
			img.skip = "an earlier build stage"
		}
		out = append(out, img)
	}
	return out
}

func composeImages(src []byte) ([]checkImage, error) {
	images, err := compose.Parse(src)
	if err != nil {
		return nil, err
	}
	var out []checkImage
	for _, c := range images {
		img := checkImage{
			line: c.Line, image: c.Image, resolved: c.Image, platform: c.Platform, service: c.Service,
			skip: c.Problem,
			edits: func(image string) ([]textedit.Edit, error) {
				return []textedit.Edit{{Start: c.Start, End: c.End, Old: c.Image, New: image}}, nil
			},
		}
		switch {
		case c.Built:
			img.skip = "built by this file"
		case img.skip == "" && strings.Contains(c.Image, "$"):
			img.skip = "uses a variable"
		}
		out = append(out, img)
	}
	return out, nil
}

// writeCheckFile replaces each suggested image in place and leaves every
// other byte alone. The rename makes the update all or nothing.
func (a *app) writeCheckFile(f *checkFile) error {
	var edits []textedit.Edit
	updated := 0
	for _, r := range f.rows {
		if r.byHand != "" {
			_, _ = fmt.Fprintf(a.stderr, "hubtui: %s:%d: %s; update it by hand\n", f.display, r.Line, r.byHand)
		}
		if len(r.edits) > 0 {
			edits = append(edits, r.edits...)
			updated++
		}
	}
	if updated == 0 {
		return nil
	}
	out, n := textedit.Apply(f.src, edits)
	if n != len(edits) {
		// An image can take two edits, so a partial update could mix versions.
		return fmt.Errorf("updating %s: edits overlap; nothing was written", f.display)
	}
	if err := writeFileAtomic(f.path, out); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(a.stderr, "hubtui: updated %d %s in %s\n", updated, plural(updated, "reference", "references"), f.display)
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("updating %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".hubtui-*")
	if err != nil {
		return fmt.Errorf("updating %s: %w", path, err)
	}
	// Removing after a successful rename fails harmlessly.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("updating %s: %w", path, err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("updating %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("updating %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("updating %s: %w", path, err)
	}
	return nil
}

type checkOutcome struct {
	res hub.CheckResult
	err error
}

// checker looks each distinct reference up once, however many lines and
// files repeat it.
type checker struct {
	ctx context.Context
	reg hub.Registry
	// line is the version-line scope; Platform is set per image.
	line hub.LineOptions
	seen map[string]checkOutcome
}

func (c *checker) check(from checkImage) checkRow {
	row := checkRow{checkJSON: checkJSON{
		Line: from.line, Stage: from.stage, Service: from.service, Platform: from.platform, Image: from.image,
	}}
	if from.resolved != "" && from.resolved != from.image {
		row.Resolved = &from.resolved
	}
	skip := func(why string) checkRow {
		row.Status, row.Detail = statusSkipped, why
		return row
	}
	if from.skip != "" {
		return skip(from.skip)
	}
	ref, err := hub.ParseReference(from.resolved)
	switch {
	case errors.Is(err, hub.ErrNotDockerHub):
		return skip("not on docker hub")
	case err != nil:
		row.Status, row.Detail = statusError, err.Error()
		return row
	case ref.Tag == "" && ref.Digest != "":
		return skip("pinned by digest only; add the tag to check it")
	case ref.Tag == "":
		ref.Tag = "latest" // what docker pulls
	}

	// A variable platform ($BUILDPLATFORM) is only known when docker runs.
	var platform string
	if from.platform != "" && !strings.Contains(from.platform, "$") {
		platform = strings.ToLower(from.platform)
	}
	key := strings.Join([]string{ref.Repo.String(), ref.Tag, ref.Digest, platform}, " ")
	out, ok := c.seen[key]
	if !ok {
		opts := c.line
		opts.Platform = platform
		out.res, out.err = hub.CheckReference(c.ctx, c.reg, ref, opts)
		c.seen[key] = out
	}
	if out.err != nil {
		row.Status, row.Detail = statusError, out.err.Error()
		return row
	}
	row.Status, row.Partial = string(out.res.Status), out.res.Partial
	if row.Partial {
		row.Detail = "a newer tag may exist past docker hub's paging limit"
	}
	if out.res.Status == hub.CheckOK {
		return row
	}
	pinned, err := hub.PinnedReference(ref.Repo, out.res.Suggested)
	if err != nil {
		row.Status, row.Detail = statusError, err.Error()
		return row
	}
	// Keep the name as the file writes it (docker.io/library/postgres
	// stays that way); only the tag and digest change.
	suggested := imageName(from.resolved) + strings.TrimPrefix(pinned, ref.Repo.String())
	row.Suggested = &suggested
	if row.edits, err = from.edits(suggested); err != nil {
		row.byHand = err.Error()
		if row.Detail != "" {
			row.Detail += "; "
		}
		row.Detail += "by hand: " + row.byHand
	}
	return row
}

// imageName is image without its tag and digest.
func imageName(image string) string {
	name, _, _ := strings.Cut(image, "@")
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		name = name[:i]
	}
	return name
}

func (a *app) checkJSONOut(files []*checkFile) int {
	out := []checkJSON{}
	for _, f := range files {
		for _, r := range f.rows {
			out = append(out, r.checkJSON)
		}
	}
	return a.writeJSON(out)
}

func (a *app) checkTable(files []*checkFile) int {
	var rows [][]string
	for _, f := range files {
		for _, r := range f.rows {
			update := r.Detail
			if r.Suggested != nil {
				update = shortenDigest(*r.Suggested)
				if r.Detail != "" {
					update += " (" + r.Detail + ")"
				}
			}
			rows = append(rows, []string{
				r.File + ":" + strconv.Itoa(r.Line),
				shortenDigest(r.Image),
				r.Status,
				update,
			})
		}
	}
	return a.writeTable([]string{"LOCATION", "IMAGE", "STATUS", "UPDATE"}, rows)
}

// shortenDigest keeps a pinned reference readable in a table column; the
// JSON and --write use the full digest.
func shortenDigest(ref string) string {
	name, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return ref
	}
	return name + "@sha256:" + format.ShortDigest(digest) + "…"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
