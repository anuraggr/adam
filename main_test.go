package main

import "testing"

func TestDownloadFilename(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://example.com/path/file.zip?token=secret", "file.zip"},
		{"https://example.com/my%20file.zip", "my file.zip"},
		{"https://example.com/a/b/c.tar.gz#frag", "c.tar.gz"},
		{"https://example.com/%2e%2e%2fetc%2fpasswd", "passwd"},
		{"https://example.com/", "download"},
	}
	for _, c := range cases {
		if got := downloadFilename(c.in); got != c.want {
			t.Errorf("downloadFilename(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"../../evil.bin", ".._.._evil.bin"},
		{`..\evil.bin`, ".._evil.bin"},
		{"a/b", "a_b"},
		{"", "download"},
		{".", "download"},
		{"..", "download"},
		{"normal file.bin", "normal file.bin"},
	}
	for _, c := range cases {
		if got := sanitizeFilename(c.in); got != c.want {
			t.Errorf("sanitizeFilename(%q)=%q want %q", c.in, got, c.want)
		}
	}
}
