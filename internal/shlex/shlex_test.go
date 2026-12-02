package shlex

import "testing"

// Expected values are the quoting a POSIX shell expects, matching the
// output of earlier releases.
func TestQuote(t *testing.T) {
	cases := map[string]string{
		"":                      "''",
		"plain":                 "plain",
		"a/b-c_d.e,f:g=h+i%j@k": "a/b-c_d.e,f:g=h+i%j@k",
		"two words":             "'two words'",
		"a'b":                   `'a'"'"'b'`,
		"é":                     "'é'",
		"$HOME":                 "'$HOME'",
		"tab\there":             "'tab\there'",
		"~user":                 "'~user'",
		"*":                     "'*'",
	}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJoin(t *testing.T) {
	got := Join([]string{"sudo", "chmod", "go-w", "--", "/srv/my dir"})
	want := "sudo chmod go-w -- '/srv/my dir'"
	if got != want {
		t.Fatalf("Join = %q, want %q", got, want)
	}
	if got := Join(nil); got != "" {
		t.Fatalf("Join(nil) = %q", got)
	}
}
