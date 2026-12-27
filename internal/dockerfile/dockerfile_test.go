package dockerfile

import (
	"slices"
	"strings"
	"testing"

	"github.com/davidhfrankelcodes/hubtui/internal/textedit"
)

type want struct {
	line     int
	image    string
	platform string
	stage    string
}

func got(froms []Ref) []want {
	var out []want
	for _, f := range froms {
		out = append(out, want{f.Line, f.Image, f.Platform, f.Stage})
	}
	return out
}

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []want
	}{
		{
			name: "multi-stage",
			src: `# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.1-alpine@sha256:8a59 AS build
RUN go build ./...

from scratch
COPY --from=build /out /out
`,
			want: []want{{2, "golang:1.27.1-alpine@sha256:8a59", "$BUILDPLATFORM", "build"}, {5, "scratch", "", ""}},
		},
		{
			name: "lowercase as and extra spaces",
			src:  "  FROM\tpostgres:17   as   db\n",
			want: []want{{1, "postgres:17", "", "db"}},
		},
		{
			name: "continuation puts the image on the next line",
			src:  "FROM \\\n  --platform=linux/arm64 \\\n  # a comment inside the continuation\n\n  node:22-slim \\\n  AS web\n",
			want: []want{{5, "node:22-slim", "linux/arm64", "web"}},
		},
		{
			name: "escape directive",
			src:  "# escape=`\nFROM mcr.microsoft.com/windows/servercore:ltsc2022 `\n  AS base\nRUN dir C:\\\n",
			want: []want{{2, "mcr.microsoft.com/windows/servercore:ltsc2022", "", "base"}},
		},
		{
			// A backslash is a path separator under escape=`, not a continuation.
			name: "backslash under backtick escape",
			src:  "# escape=`\nRUN echo C:\\\nFROM alpine:3.22\n",
			want: []want{{3, "alpine:3.22", "", ""}},
		},
		{
			name: "directive after a comment is just a comment",
			src:  "# hello\n# escape=`\nFROM alpine `\n",
			want: []want{{3, "alpine", "", ""}},
		},
		{
			name: "heredoc bodies are not instructions",
			src: `FROM alpine:3.22
RUN <<EOF
FROM this is shell
EOF
COPY <<-"CONF" /etc/app.conf
	FROM also not
	CONF
FROM debian:trixie
`,
			want: []want{{1, "alpine:3.22", "", ""}, {8, "debian:trixie", "", ""}},
		},
		{
			name: "two heredocs on one line",
			src:  "FROM a\nRUN <<ONE cat - <<TWO\nFROM x\nONE\nFROM y\nTWO\nFROM b\n",
			want: []want{{1, "a", "", ""}, {7, "b", "", ""}},
		},
		{
			name: "commented-out FROM",
			src:  "# FROM old:1\nFROM new:2\n",
			want: []want{{2, "new:2", "", ""}},
		},
		{
			name: "CRLF",
			src:  "FROM alpine:3.22 AS a\r\nFROM \\\r\n  busybox\r\n",
			want: []want{{1, "alpine:3.22", "", "a"}, {3, "busybox", "", ""}},
		},
		{
			name: "build args",
			src:  "ARG GO=1.27\nFROM golang:${GO}-alpine\n",
			want: []want{{2, "golang:${GO}-alpine", "", ""}},
		},
		{
			name: "FROM without an image",
			src:  "FROM\nFROM --platform=linux/amd64\n",
			want: nil,
		},
		{
			name: "no trailing newline",
			src:  "FROM alpine",
			want: []want{{1, "alpine", "", ""}},
		},
		{name: "empty", src: "", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			froms := Parse([]byte(tt.src))
			if g := got(froms); !slices.Equal(g, tt.want) {
				t.Errorf("Parse = %+v\nwant    %+v", g, tt.want)
			}
			// The offsets must point at exactly the image as written.
			for _, f := range froms {
				if f.Start >= 0 && tt.src[f.Start:f.End] != f.Image {
					t.Errorf("offsets of %q point at %q", f.Image, tt.src[f.Start:f.End])
				}
			}
		})
	}
}

func TestRewrite(t *testing.T) {
	src := "FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build\r\n" +
		"RUN <<EOF\nFROM golang:1.27-alpine\nEOF\n" +
		"FROM \\\n  golang:1.27-alpine\n" +
		"FROM alpine # not a comment to docker, but kept as is\n"
	froms := Parse([]byte(src))
	if len(froms) != 3 {
		t.Fatalf("parsed %d FROMs", len(froms))
	}
	var edits []textedit.Edit
	for _, f := range froms[:2] {
		edits = append(edits, textedit.Edit{Start: f.Start, End: f.End, Old: f.Image, New: "golang:1.28-alpine@sha256:abc"})
	}
	out, n := textedit.Apply([]byte(src), edits)
	want := "FROM --platform=$BUILDPLATFORM golang:1.28-alpine@sha256:abc AS build\r\n" +
		"RUN <<EOF\nFROM golang:1.27-alpine\nEOF\n" +
		"FROM \\\n  golang:1.28-alpine@sha256:abc\n" +
		"FROM alpine # not a comment to docker, but kept as is\n"
	if string(out) != want || n != 2 {
		t.Errorf("applied %d:\n%s\nwant:\n%s", n, out, want)
	}
}

// An image split by a continuation cannot be replaced as one span.
func TestSplitImageIsNotRewritable(t *testing.T) {
	src := "FROM golang:1.27\\\n-alpine\n"
	froms := Parse([]byte(src))
	if len(froms) != 1 || froms[0].Image != "golang:1.27-alpine" || froms[0].Start != -1 {
		t.Fatalf("froms = %+v", froms)
	}
}

// Parse must never panic, and its offsets must always point at the image
// as written, or --write would corrupt the file.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"FROM a\n", "# escape=`\nFROM a `\n AS b\n", "FROM \\\n\\\nb\n", "RUN <<A <<-B\nA\n\tB\nFROM c",
		"FROM --platform=x\r\n", "FROM a\\", "\\\n", "FROM a\\\r\nb",
	} {
		f.Add(s)
	}
	for _, s := range []string{
		"ARG A=1 B=\"$A\"\nFROM a:${B:-2}@c\nCOPY --from='d' x y", "ARG A=\\\n1\nFROM $A\nCOPY --from=0 --from= a",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		for _, fr := range Parse([]byte(src)) {
			if edits, err := fr.Edits("a:2@sha256:b"); err == nil {
				if _, n := textedit.Apply([]byte(src), edits); n != len(edits) {
					t.Fatalf("%d of %d edits of %q applied", n, len(edits), fr.Image)
				}
			}
			if fr.Start >= 0 && src[fr.Start:fr.End] != fr.Image {
				t.Fatalf("offsets of %q point at %q", fr.Image, src[fr.Start:fr.End])
			}
			if fr.Line < 1 || fr.Line > strings.Count(src, "\n")+1 {
				t.Fatalf("line %d out of range", fr.Line)
			}
		}
	})
}

func TestParseCopyFrom(t *testing.T) {
	src := "FROM a AS Build\nCOPY --from=build /x /x\nCOPY --from=0 /x /x\nCOPY --chown=1:1 --from=nginx:1.31 --link /x /x\n" +
		"FROM b\ncopy \\\n  --from=\"redis:8\" /x /x\nCOPY --from=$X /x /x\nCOPY /y --from=no\nRUN <<EOF\nCOPY --from=no a b\nEOF\n"
	type ref struct {
		line         int
		image, stage string
		problem      bool
	}
	var got []ref
	for _, r := range Parse([]byte(src)) {
		got = append(got, ref{r.Line, r.Image, r.Stage, r.Problem != ""})
		if src[r.Start:r.End] != r.Image {
			t.Errorf("offsets of %q point at %q", r.Image, src[r.Start:r.End])
		}
	}
	want := []ref{{1, "a", "Build", false}, {4, "nginx:1.31", "Build", false}, {5, "b", "", false}, {7, "redis:8", "", false}, {8, "$X", "", true}}
	if !slices.Equal(got, want) {
		t.Errorf("Parse = %+v\nwant    %+v", got, want)
	}
}

func TestBuildArgs(t *testing.T) {
	const pin = "@sha256:new"
	tests := []struct {
		name, src string
		resolved  string // of the last reference
		problem   string
		newImage  string
		want      string // the file after the edits
		byHand    string
	}{
		{
			name: "version at the end", src: "ARG V=1.27\nFROM golang:${V}\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, want: "ARG V=1.28" + pin + "\nFROM golang:${V}\n",
		},
		{
			name: "whole image, quoted", src: "# V is the image\r\narg A=x V=\"golang:1.27\"\r\nFROM $V AS b\r\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, want: "# V is the image\r\narg A=x V=\"golang:1.28" + pin + "\"\r\nFROM $V AS b\r\n",
		},
		{
			name: "digest already on the FROM line", src: "ARG V=1.27\nFROM golang:${V}-alpine@sha256:old\n",
			resolved: "golang:1.27-alpine@sha256:old", newImage: "golang:1.28-alpine" + pin, want: "ARG V=1.28\nFROM golang:${V}-alpine" + pin + "\n",
		},
		{
			name: "only the digest moved, so sharing is fine", src: "ARG V=1.27\nFROM golang:$V@sha256:old\nARG V\n",
			resolved: "golang:1.27@sha256:old", newImage: "golang:1.27" + pin, want: "ARG V=1.27\nFROM golang:$V" + pin + "\nARG V\n",
		},
		{
			name: "nowhere for a digest", src: "ARG V=1.27\nFROM golang:${V}-alpine\n",
			resolved: "golang:1.27-alpine", newImage: "golang:1.28-alpine" + pin, byHand: "ARG V alone",
		},
		{
			name: "used by a stage", src: "ARG V=1.27\nFROM golang:${V}\nARG V\nRUN echo $V\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, byHand: "used elsewhere",
		},
		{
			name: "chained defaults", src: "ARG V=1.27\nARG I=golang:$V\nFROM $I\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, byHand: "not a plain value",
		},
		{
			name: "two args", src: "ARG I=golang\nARG V=1.27\nFROM $I:$V\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, byHand: "single ARG",
		},
		{
			name: "fallback", src: "ARG V\nFROM golang:${V:-1.27}\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, byHand: "single ARG",
		},
		{
			name: "default wins over fallback", src: "ARG V=1.27\nFROM golang:${V:-1.2}\n",
			resolved: "golang:1.27", newImage: "golang:1.28" + pin, want: "ARG V=1.28" + pin + "\nFROM golang:${V:-1.2}\n",
		},
		{name: "no default", src: "ARG V\nFROM golang:$V\n", problem: "build arg V has no default"},
		{name: "declared too late", src: "FROM a\nARG V=1\nFROM golang:$V\n", problem: "build arg V has no default"},
		{name: "odd expression", src: "ARG V=1\nFROM golang:${V%.*}\n", problem: "not supported"},
		{name: "odd default", src: "ARG V=\"1 2\"\nFROM golang:$V\n", problem: "not a plain value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refs := Parse([]byte(tt.src))
			r := refs[len(refs)-1]
			if r.Resolved != tt.resolved || !strings.Contains(r.Problem, tt.problem) || (r.Problem == "") != (tt.problem == "") {
				t.Fatalf("resolved %q, problem %q", r.Resolved, r.Problem)
			}
			if tt.problem != "" {
				return
			}
			edits, err := r.Edits(tt.newImage)
			if tt.byHand != "" {
				if err == nil || !strings.Contains(err.Error(), tt.byHand) {
					t.Errorf("edits %+v, err %v; want %q", edits, err, tt.byHand)
				}
				return
			}
			out, _ := textedit.Apply([]byte(tt.src), edits)
			if err != nil || string(out) != tt.want {
				t.Errorf("err %v, file:\n%s\nwant:\n%s", err, out, tt.want)
			}
			// What docker will read must be exactly the new image.
			if refs := Parse(out); refs[len(refs)-1].Resolved != tt.newImage {
				t.Errorf("now resolves to %q, want %q", refs[len(refs)-1].Resolved, tt.newImage)
			}
		})
	}
}
