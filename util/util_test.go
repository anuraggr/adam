package util

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{-5, "0 B"},
		{0, "0 B"},
		{512, "512.0 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1048576, "1.0 MB"},
	}
	for _, c := range cases {
		if got := FormatBytes(c.in); got != c.want {
			t.Errorf("FormatBytes(%d)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestFormatSpeed(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{-1.5, "-- B/s"},
		{0, "-- B/s"},
		{512, "512.0 B/s"},
		{2048, "2.0 KB/s"},
	}
	for _, c := range cases {
		if got := FormatSpeed(c.in); got != c.want {
			t.Errorf("FormatSpeed(%f)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestTruncateString(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello world", 8, "hello..."},
		{"héllo wörld", 8, "héllo..."},
		{"hello", 3, "hel"},
		{"hello", 0, ""},
		{"hello", -1, ""},
	}
	for _, c := range cases {
		if got := TruncateString(c.in, c.max); got != c.want {
			t.Errorf("TruncateString(%q,%d)=%q want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestGetConfigDirFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// a relative XDG_CONFIG_HOME makes os.UserConfigDir fail
	t.Setenv("XDG_CONFIG_HOME", "relative/path")

	want := filepath.Join(home, ".config", "adam")
	if got := GetConfigDir(); got != want {
		t.Errorf("GetConfigDir()=%q want %q", got, want)
	}
	if info, err := os.Stat(want); err != nil || info.Mode().Perm()&0700 != 0700 {
		t.Errorf("config dir not created owner-only: %v %v", info, err)
	}
}
