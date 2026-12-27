package compose

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// want leaves out the offsets, which every case checks against the source.
type want struct {
	line                              int
	service, image, platform, problem string
	built                             bool
}

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []want
	}{
		{
			name: "plain, quoted and commented",
			src: "name: x\nservices:\n  web:\n    image: nginx:1.31 # keep\n\n  db:\n    image: \"postgres:17\"\n" +
				"    platform: linux/arm64\n  'cache':\n    \"image\" : 'redis:8'\nvolumes:\n  data:\n    image: no\n",
			want: []want{
				{line: 4, service: "web", image: "nginx:1.31"},
				{line: 7, service: "db", image: "postgres:17", platform: "linux/arm64"},
				{line: 10, service: "cache", image: "redis:8"},
			},
		},
		{
			name: "CRLF, BOM and no trailing newline",
			src:  "\ufeffservices:\r\n  a:\r\n    image: nginx:1\r\n  b:\r\n    image: redis:8",
			want: []want{{line: 3, service: "a", image: "nginx:1"}, {line: 5, service: "b", image: "redis:8"}},
		},
		{
			name: "only a service's own image key counts",
			src: "image: top\nservices:\n  a:\n    labels:\n      image: label\n    volumes:\n    - type: image\n      image: vol\n" +
				"    configs:\n      - image: conf\n    image: nginx:1\nx-notes:\n  image: unanchored\n",
			want: []want{{line: 11, service: "a", image: "nginx:1"}},
		},
		{
			name: "text that only looks like keys",
			src: "services:\n  a:\n    command: |\n      services:\n        z:\n          image: block\n    entrypoint: \"\n    image: quoted\n    \"\n" +
				"    environment: {\n    image: flow, x: \"}\", y: don't }\n    healthcheck:\n      test:\n      - |\n        image: item\n" +
				"    user: some\n      text\n    image: nginx:1\n",
			want: []want{{line: 18, service: "a", image: "nginx:1"}},
		},
		{
			name: "built images, also when another service runs them",
			src:  "services:\n  web:\n    build: .\n    image: me/app:dev\n  worker:\n    image: me/app:dev\n  only:\n    build:\n      context: .\n",
			want: []want{
				{line: 4, service: "web", image: "me/app:dev", built: true},
				{line: 6, service: "worker", image: "me/app:dev", built: true},
			},
		},
		{
			name: "templates merged into services",
			src: "x-app: &app\n  image: nginx:1\n  platform: linux/amd64\nx-more:\n  db: &db\n    image: postgres:17\n" +
				"services:\n  a:\n    <<: *app\n  b:\n    <<: [*app, *db]\n  c:\n    <<:\n      - *app\n    image: redis:8\n",
			want: []want{
				{line: 2, service: "x-app", image: "nginx:1", platform: "linux/amd64"},
				{line: 6, service: "db", image: "postgres:17"},
				{line: 15, service: "c", image: "redis:8", platform: "linux/amd64"},
			},
		},
		{
			name: "build and image meeting through a merge",
			src: "x-b: &b\n  build: .\nx-i: &i\n  image: me/other\nservices:\n  a:\n    <<: *b\n    image: me/app\n" +
				"  c:\n    <<: *i\n    build: .\n",
			want: []want{
				{line: 4, service: "x-i", image: "me/other", built: true},
				{line: 8, service: "a", image: "me/app", built: true},
			},
		},
		{
			name: "an aliased image is reported once, where it is written",
			src:  "x-img: &img postgres:17\nservices:\n  a:\n    image: *img\n  b:\n    image: *img\n",
			want: []want{{line: 1, service: "a", image: "postgres:17"}},
		},
		{
			name: "unreadable images are reported, not dropped",
			src: "services:\n  a: {image: nginx}\n  b:\n    image: >-\n      nginx\n  c:\n    image: \"ngi\\x6ex\"\n  d:\n    image: *nope\n" +
				"  e:\n    <<: *nope\n  f:\n    image: !!str nginx\n  g:\n    image: nginx\n    platform: >-\n      linux/amd64\n",
			want: []want{
				{line: 2, service: "a", problem: problemFlow},
				{line: 4, service: "b", image: ">-", problem: problemValue},
				{line: 7, service: "c", image: `ngi\x6ex`, problem: problemValue},
				{line: 9, service: "d", image: "*nope", problem: problemAlias},
				{line: 11, service: "e", image: "*nope", problem: problemMerge},
				{line: 13, service: "f", image: "nginx", problem: problemValue},
				{line: 15, service: "g", image: "nginx", problem: problemPlatform},
			},
		},
		{
			name: "spaces inside quotes",
			src:  "services:\n  a:\n    image: \" nginx\"\n",
			want: []want{{line: 3, service: "a", image: "nginx", problem: problemValue}},
		},
		{
			name: "several documents",
			src:  "services:\n  a:\n    image: nginx:1\n---\nservices:\n  a:\n    image: nginx:2\n",
			want: []want{{line: 3, service: "a", image: "nginx:1"}, {line: 7, service: "a", image: "nginx:2"}},
		},
		{name: "override without images", src: "services:\n  a:\n    ports: []\n  b:\n"},
		{name: "include only", src: "include:\n  - other.yaml\n"},
		{name: "no services", src: "services: {}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			images, err := Parse([]byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			var got []want
			for _, m := range images {
				got = append(got, want{m.Line, m.Service, m.Image, m.Platform, m.Problem, m.Built})
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Parse = %+v\nwant    %+v", got, tt.want)
			}
			checkSpans(t, tt.src, images)
		})
	}
}

func checkSpans(t *testing.T, src string, images []Image) {
	t.Helper()
	for _, m := range images {
		if (m.Start < 0) != (m.Problem != "") {
			t.Fatalf("%+v: only unreadable images lack a span", m)
		}
		if m.Start >= 0 && src[m.Start:m.End] != m.Image {
			t.Fatalf("offsets of %q point at %q", m.Image, src[m.Start:m.End])
		}
		if m.Line < 1 || m.Line > strings.Count(src, "\n")+1 {
			t.Fatalf("line %d out of range", m.Line)
		}
	}
}

// Files that cannot be followed fail instead of looking up to date.
func TestParseErrors(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"empty", "", "no services"},
		{"another kind of YAML", "apiVersion: v1\nkind: Pod\n", "no services"},
		{"JSON", `{"services": {}}`, "line 1: the file is not"},
		{"inline services", "services: {a: {image: x}}\n", "line 1: services is not"},
		{"tab", "services:\n\ta:\n", "line 2: indented with a tab"},
		{"unclosed quote", "services:\n  a:\n    image: \"nginx\n", "line 3: unclosed quote"},
		{"unclosed bracket", "services:\n  a:\n    ports: [80\n", "line 3: unclosed ["},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			images, err := Parse([]byte(tt.src))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Parse = %+v, %v; want error %q", images, err, tt.want)
			}
		})
	}
	if _, err := Parse(nil); !errors.Is(err, ErrNoServices) {
		t.Errorf("err = %v, want ErrNoServices", err)
	}
}

// Parse must never panic, and its offsets must always point at the image
// as written, or --write would corrupt the file.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"services:\n  a:\n    image: b # c\n", "x-a: &a\n  image: 'b'\nservices:\n  c:\n    <<: [*a]\n",
		"services:\r\n  a:\r\n    image: &i \"b\"\r\n  c:\r\n    image: *i", "services:\n  a:\n  - - image: |\n     x\n",
		"---\nservices:\n  a: {b: [\"c\", d]}\n", "\ufeffservices:\n  a:\n    <<: &x\n    image: !t\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		images, err := Parse([]byte(src))
		if err == nil {
			checkSpans(t, src, images)
		}
	})
}
