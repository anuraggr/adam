package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckServerSupportRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
		w.Header().Set("Content-Disposition", `attachment; filename="real name.bin"`)
		w.Header().Set("Content-Range", "bytes 0-0/12345")
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte{0})
	}))
	defer server.Close()

	info, err := checkServerSupport(server.URL + "/file.bin?token=x")
	if err != nil {
		t.Fatal(err)
	}
	if info.size != 12345 || !info.rangeSupported {
		t.Errorf("size/rangeSupported = %d/%v want 12345/true", info.size, info.rangeSupported)
	}
	if info.etag != `"v1"` || info.lastModified == "" || info.filename != "real name.bin" {
		t.Errorf("identity fields wrong: %+v", info)
	}
}

func TestCheckServerSupportNoRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6789")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	info, err := checkServerSupport(server.URL + "/file.bin")
	if err != nil {
		t.Fatal(err)
	}
	if info.size != 6789 || info.rangeSupported {
		t.Errorf("size/rangeSupported = %d/%v want 6789/false", info.size, info.rangeSupported)
	}
}

func TestCheckServerSupportBadContentRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-0/*")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer server.Close()

	if _, err := checkServerSupport(server.URL + "/file.bin"); err == nil {
		t.Errorf("expected error for unknown total size")
	}
}

func TestContentDispositionFilename(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{`attachment; filename="a b.zip"`, "a b.zip"},
		{`attachment; filename=plain.bin`, "plain.bin"},
		{"attachment; filename*=UTF-8''r%C3%A9sum%C3%A9.pdf", "résumé.pdf"},
		{`attachment; filename*=UTF-8''preferred.bin; filename="fallback.bin"`, "preferred.bin"},
		{"", ""},
		{"attachment", ""},
	}
	for _, c := range cases {
		if got := contentDispositionFilename(c.header); got != c.want {
			t.Errorf("contentDispositionFilename(%q)=%q want %q", c.header, got, c.want)
		}
	}
}
