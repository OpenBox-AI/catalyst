package proxy

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strings"
	"testing"
)

func TestAttributionInspect_DecodesGzipRequest(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	if _, err := zw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, enc := range []string{"gzip", "x-gzip", "GZIP"} {
		h := http.Header{"Content-Encoding": {enc}, "X-Api-Key": {"sk-ant-secret"}, "X-Claude-Code-Session-Id": {"s1"}}
		r := FromAttribution("POST", "api.anthropic.com", "/v1/messages?beta=true", h, z.Bytes())
		if r.Undecodable || !bytes.Equal(r.Body, body) {
			t.Fatalf("%s: undecodable %v body %q", enc, r.Undecodable, r.Body)
		}
		if r.Path != "/v1/messages" {
			t.Fatalf("path %q keeps the query", r.Path)
		}
		if _, ok := r.Headers["X-Api-Key"]; ok {
			t.Fatal("credential headers must be scrubbed")
		}
		if r.Headers["X-Claude-Code-Session-Id"] != "s1" {
			t.Fatalf("headers = %v", r.Headers)
		}
	}
	plain := FromAttribution("POST", "h", "/v1/messages", http.Header{"Content-Encoding": {"identity"}}, body)
	if plain.Undecodable || !bytes.Equal(plain.Body, body) {
		t.Fatal("identity is no encoding")
	}
	bad := FromAttribution("POST", "h", "/v1/messages", http.Header{"Content-Encoding": {"gzip"}}, []byte("not gzip"))
	if !bad.Undecodable || bad.Body != nil {
		t.Fatal("a corrupt gzip body is undecodable")
	}
}

func TestAttributionInspect_CountsUndecodableEncoding(t *testing.T) {
	for _, enc := range []string{"zstd", "br", "gzip, br", "deflate"} {
		r := FromAttribution("POST", "h", "/v1/messages", http.Header{"Content-Encoding": {enc}}, []byte{0x28, 0xb5, 0x2f, 0xfd})
		if !r.Undecodable || r.Body != nil {
			t.Fatalf("%s: undecodable %v", enc, r.Undecodable)
		}
		if p := Parse(Request{Shape: ShapeMessages, Body: r.Body, Window: r.Window, Undecodable: r.Undecodable}); !p.Unparsed || len(p.Messages) != 0 {
			t.Fatalf("%s: an undecodable body parses to nothing: %+v", enc, p)
		}
	}
	two := FromAttribution("POST", "h", "/v1/messages", http.Header{"Content-Encoding": {"gzip", "gzip"}}, []byte("x"))
	if !two.Undecodable {
		t.Fatal("two encoding layers are undecodable")
	}
}

func TestRawRequest_WindowIsNewestBytesMarkedUnparsed(t *testing.T) {
	body := []byte(strings.Repeat("a", 60<<10) + "NEWEST")
	w := RawRequest{Body: body}.Window()
	if !strings.HasPrefix(w, unparsedMarker) || !strings.HasSuffix(w, "NEWEST") || len(w) > len(unparsedMarker)+windowBytes {
		t.Fatalf("window len %d", len(w))
	}
	if (RawRequest{}).Window() != "" {
		t.Fatal("no body, no window")
	}
	small := RawRequest{Body: []byte("héllo")}.Window()
	if small != unparsedMarker+"héllo" {
		t.Fatalf("small window %q", small)
	}
}
