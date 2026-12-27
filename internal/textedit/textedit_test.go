package textedit

import "testing"

func TestApply(t *testing.T) {
	const src = "one two\r\nthree"
	tests := []struct {
		name  string
		edits []Edit
		want  string
		n     int
	}{
		{name: "none", want: src},
		{
			name:  "out of order",
			edits: []Edit{{9, 14, "three", "3"}, {0, 3, "one", "1"}},
			want:  "1 two\r\n3", n: 2,
		},
		{name: "stale", edits: []Edit{{0, 3, "six", "6"}}, want: src},
		{name: "no span", edits: []Edit{{-1, 0, "", "x"}}, want: src},
		{name: "past the end", edits: []Edit{{9, 99, "three", "3"}}, want: src},
		{name: "same span twice", edits: []Edit{{0, 3, "one", "1"}, {0, 3, "one", "1"}}, want: "1 two\r\nthree", n: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, n := Apply([]byte(src), tt.edits)
			if string(got) != tt.want || n != tt.n {
				t.Errorf("Apply = %q, %d; want %q, %d", got, n, tt.want, tt.n)
			}
		})
	}
}
