package httpfoundation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRequestBags(t *testing.T) {
	raw := httptest.NewRequest("POST", "/blog/42?page=3&tags=a&tags=b&debug=on", strings.NewReader("title=Hello&draft=1"))
	raw.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	r := NewRequest(raw)

	if r.Query.Int("page", 1) != 3 || r.Query.Int("missing", 7) != 7 || r.Query.Int("debug", 9) != 9 {
		t.Fatal("Query.Int")
	}
	if got := r.Query.Values("tags"); len(got) != 2 {
		t.Fatalf("tags = %v", got)
	}
	if !r.Query.Bool("debug") || r.Query.Bool("page") || r.Query.Has("nope") || r.Query.GetOr("nope", "d") != "d" {
		t.Fatal("Query helpers")
	}
	if r.Post.Get("title") != "Hello" || !r.Post.Bool("draft") {
		t.Fatalf("Post = %v", r.Post.All())
	}
	// The query string never leaks into the POST bag.
	if r.Post.Has("page") {
		t.Fatal("Post must only hold body parameters")
	}

	r.Attributes.Set("id", "42")
	r.Attributes.Set("nil", nil)
	if n, err := r.Attributes.Int("id"); err != nil || n != 42 {
		t.Fatalf("Int = %d, %v", n, err)
	}
	if _, err := r.Attributes.Int("missing"); err == nil {
		t.Fatal("missing attribute must be an error")
	}
	r.Attributes.Set("slug", "abc")
	if _, err := r.Attributes.Int("slug"); err == nil {
		t.Fatal("non-numeric attribute must be an error")
	}
	if r.Attributes.String("nil") != "" || !r.Attributes.Has("nil") || r.Attributes.String("slug") != "abc" {
		t.Fatal("String/Has")
	}
	if got, ok := FromContext(r.Context()); !ok || got != r {
		t.Fatal("FromContext")
	}
	r.SetContext(context.WithValue(r.Context(), "k", "v"))
	if got, ok := FromContext(r.Context()); !ok || got != r || r.Context().Value("k") != "v" {
		t.Fatal("SetContext must keep the request reachable")
	}
}

func TestContentAndJSON(t *testing.T) {
	type payload struct {
		Title string `json:"title"`
	}
	newReq := func(body string) *Request {
		return NewRequest(httptest.NewRequest("POST", "/", strings.NewReader(body)))
	}

	r := newReq(`{"title":"Hi"}`)
	var p payload
	if err := r.DecodeJSON(&p); err != nil || p.Title != "Hi" {
		t.Fatalf("DecodeJSON = %+v, %v", p, err)
	}
	// Content is cached and the standard body stays readable.
	again, _ := r.Content()
	std, _ := io.ReadAll(r.Body)
	if string(again) != `{"title":"Hi"}` || string(std) != string(again) {
		t.Fatalf("content = %q / %q", again, std)
	}

	for name, body := range map[string]string{
		"unknown field": `{"title":"x","admin":true}`,
		"malformed":     `{"title":`,
		"trailing data": `{"title":"x"} {"title":"y"}`,
		"wrong type":    `{"title":3}`,
	} {
		if err := newReq(body).DecodeJSON(&p); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if err := newReq("  ").DecodeJSON(&p); !errors.Is(err, ErrEmptyBody) {
		t.Fatalf("err = %v", err)
	}

	big := newReq(strings.Repeat("a", 100))
	big.MaxBodySize = 10
	_, err := big.Content()
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("err = %v, want MaxBytesError", err)
	}
	if _, err2 := big.Content(); err2 == nil {
		t.Fatal("the error must be remembered")
	}
}

func TestTrustedProxies(t *testing.T) {
	trusted, err := ParseTrustedProxies("10.0.0.0/8", "192.168.1.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTrustedProxies("not-an-ip"); err == nil {
		t.Fatal("expected a parse error")
	}
	if p, _ := ParseTrustedProxies("private_ranges"); !p.contains("127.0.0.1") || p.contains("8.8.8.8") {
		t.Fatal("private_ranges")
	}

	build := func(remote string, trust bool) *Request {
		raw := httptest.NewRequest("GET", "http://internal:8080/path?x=1", nil)
		raw.RemoteAddr = remote
		raw.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.2")
		raw.Header.Set("X-Forwarded-Proto", "https")
		raw.Header.Set("X-Forwarded-Host", "example.com")
		r := NewRequest(raw)
		if trust {
			r.SetTrustedProxies(trusted)
		}
		return r
	}

	// Forwarded headers from an untrusted peer are ignored: they are forgeable.
	for _, r := range []*Request{build("198.51.100.9:1234", true), build("10.0.0.1:1234", false)} {
		if r.IsSecure() || r.HTTPHost() != "internal:8080" || !strings.HasPrefix(r.URI(), "http://internal:8080/path?x=1") {
			t.Fatalf("untrusted: secure=%v host=%s uri=%s", r.IsSecure(), r.HTTPHost(), r.URI())
		}
	}
	if ip := build("198.51.100.9:1234", true).ClientIP(); ip != "198.51.100.9" {
		t.Fatalf("ClientIP = %s", ip)
	}

	r := build("10.0.0.1:1234", true)
	if ip := r.ClientIP(); ip != "203.0.113.7" {
		t.Fatalf("ClientIP = %s, want the right-most untrusted address", ip)
	}
	if !r.IsSecure() || r.SchemeAndHTTPHost() != "https://example.com" {
		t.Fatalf("trusted: %s", r.SchemeAndHTTPHost())
	}
}

func TestPreferredFormat(t *testing.T) {
	tests := []struct {
		accept, format, want string
	}{
		{"", "", "html"},
		{"application/json", "", "json"},
		{"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", "", "html"},
		{"application/xml;q=0.5, application/json;q=0.9", "", "json"},
		{"application/vnd.api+json", "", "json"},
		{"image/webp, application/json;q=0", "", "html"},
		{"application/json", "xml", "xml"},
	}
	for _, tt := range tests {
		raw := httptest.NewRequest("GET", "/", nil)
		raw.Header.Set("Accept", tt.accept)
		r := NewRequest(raw)
		if tt.format != "" {
			r.Attributes.Set("_format", tt.format)
		}
		if got := r.PreferredFormat("html"); got != tt.want {
			t.Errorf("Accept %q: got %q, want %q", tt.accept, got, tt.want)
		}
	}
	if MimeType("json") != "application/json" || FormatOf("application/problem+json; charset=utf-8") != "json" || FormatOf("x/y") != "" {
		t.Fatal("MimeType/FormatOf")
	}
}

func send(t *testing.T, resp *Response, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := resp.Send(rec, req); err != nil {
		t.Fatalf("Send: %v", err)
	}
	return rec
}

func TestResponseSend(t *testing.T) {
	rec := send(t, NewResponse("<p>héllo</p>"), nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/html; charset=UTF-8" || rec.Header().Get("Content-Length") != "13" {
		t.Fatalf("unexpected %d %v", rec.Code, rec.Header())
	}

	resp := NewResponse("plain", 201).SetHeader("Content-Type", "text/plain").
		SetCookie(&http.Cookie{Name: "a", Value: "1"}).ClearCookie("old", "", "")
	rec = send(t, resp, nil)
	if rec.Code != 201 || rec.Header().Get("Content-Type") != "text/plain; charset=UTF-8" {
		t.Fatalf("unexpected %d %v", rec.Code, rec.Header())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 2 || cookies[1].MaxAge >= 0 {
		t.Fatalf("cookies = %v", cookies)
	}

	// HEAD: headers only. 204/304: no body, no content type.
	rec = send(t, NewResponse("body"), httptest.NewRequest("HEAD", "/", nil))
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "4" {
		t.Fatalf("HEAD: body=%q headers=%v", rec.Body.String(), rec.Header())
	}
	rec = send(t, NewResponse("ignored", 204), nil)
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("204: %q %v", rec.Body.String(), rec.Header())
	}

	json, err := NewJSONResponse(map[string]any{"html": "<b>&</b>"}, 202)
	if err != nil {
		t.Fatal(err)
	}
	rec = send(t, json, nil)
	if rec.Code != 202 || rec.Header().Get("Content-Type") != "application/json" || strings.ContainsAny(rec.Body.String(), "<>&") {
		t.Fatalf("json: %d %q", rec.Code, rec.Body.String())
	}
	if _, err := NewJSONResponse(make(chan int)); err == nil {
		t.Fatal("unencodable data must be an error")
	}

	redirect := NewRedirectResponse(`/login?next="x"`)
	if !redirect.IsRedirect(`/login?next="x"`) || redirect.IsRedirect("/other") || redirect.StatusCode != 302 {
		t.Fatal("redirect")
	}
	if strings.Contains(string(redirect.Content()), `next="x"`) {
		t.Fatal("the redirect body must escape the URL")
	}

	stream := NewStreamedResponse(func(w io.Writer) error {
		_, err := io.WriteString(w, "chunk1chunk2")
		return err
	})
	rec = send(t, stream, nil)
	if rec.Body.String() != "chunk1chunk2" || !rec.Flushed || !stream.IsStreamed() {
		t.Fatalf("stream: %q flushed=%v", rec.Body.String(), rec.Flushed)
	}
	failing := NewStreamedResponse(func(io.Writer) error { return errors.New("db gone") })
	if err := failing.Send(httptest.NewRecorder(), nil); err == nil {
		t.Fatal("a failing stream must report its error")
	}
}

func TestBinaryFileResponse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Range", "bytes=2-4")
	rec := send(t, NewBinaryFileResponse(path).SetDownload(`../re"port.txt`), req)
	if rec.Code != 206 || rec.Body.String() != "234" {
		t.Fatalf("range: %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="report.txt"` {
		t.Fatalf("disposition = %s", got)
	}
	if err := NewBinaryFileResponse(filepath.Join(t.TempDir(), "missing")).Send(httptest.NewRecorder(), nil); err == nil {
		t.Fatal("missing file must be an error")
	}
	if err := NewBinaryFileResponse(t.TempDir()).Send(httptest.NewRecorder(), nil); err == nil {
		t.Fatal("a directory must be an error")
	}
}

func TestHTTPCache(t *testing.T) {
	resp := NewResponse("x").SetPrivate().SetMaxAge(time.Minute).SetSharedMaxAge(time.Hour)
	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=60, s-maxage=3600" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := resp.SetNoStore().Header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	modified := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	conditional := func(method, header, value string) (*Response, bool) {
		raw := httptest.NewRequest(method, "/", nil)
		raw.Header.Set(header, value)
		r := NewResponse("body").SetETag("v1", false).SetLastModified(modified)
		return r, r.IsNotModified(NewRequest(raw))
	}
	cases := []struct {
		method, header, value string
		want                  bool
	}{
		{"GET", "If-None-Match", `"v1"`, true},
		{"GET", "If-None-Match", `W/"v1"`, true},
		{"GET", "If-None-Match", `"v0", "v1"`, true},
		{"GET", "If-None-Match", `"v2"`, false},
		{"GET", "If-None-Match", `*`, true},
		{"POST", "If-None-Match", `"v1"`, false},
		{"GET", "If-Modified-Since", modified.Format(http.TimeFormat), true},
		{"GET", "If-Modified-Since", modified.Add(-time.Hour).Format(http.TimeFormat), false},
		{"GET", "If-Modified-Since", "garbage", false},
	}
	for _, c := range cases {
		resp, got := conditional(c.method, c.header, c.value)
		if got != c.want {
			t.Errorf("%s %s: %s => %v, want %v", c.method, c.header, c.value, got, c.want)
		}
		if got && (resp.StatusCode != 304 || len(resp.Content()) != 0 || resp.Header.Get("ETag") == "") {
			t.Errorf("304 must drop the body and keep the ETag: %+v", resp)
		}
	}
}

func testSessionHandler(t *testing.T, handler SessionHandler, setNow func(time.Time)) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	setNow(now)

	// Reading an empty session creates nothing and sends no cookie.
	s := NewSession(ctx, handler, "SESSID", "", time.Hour)
	if s.IsStarted() || s.Get("user") != nil || !s.IsStarted() {
		t.Fatal("lazy start")
	}
	if send, err := s.Save(); send || err != nil {
		t.Fatalf("Save = %v, %v", send, err)
	}

	s = NewSession(ctx, handler, "SESSID", "", time.Hour)
	s.Set("user", "alice")
	s.Set("visits", 3)
	s.Set("since", now)
	s.AddFlash("success", "Saved!")
	id := s.ID()
	if !ValidSessionID(id) {
		t.Fatalf("invalid id %q", id)
	}
	if send, err := s.Save(); !send || err != nil {
		t.Fatalf("Save = %v, %v", send, err)
	}

	s = NewSession(ctx, handler, "SESSID", id, time.Hour)
	if s.GetString("user") != "alice" || s.Get("visits") != 3 || !s.Get("since").(time.Time).Equal(now) {
		t.Fatalf("round trip: %v", s.All())
	}
	if got := s.PeekFlashes("success"); len(got) != 1 {
		t.Fatalf("peek = %v", got)
	}
	if got := s.Flashes("success"); len(got) != 1 || len(s.Flashes("success")) != 0 {
		t.Fatalf("flashes are read once, got %v", got)
	}

	// Login: the id changes, the data follows, the old id is destroyed.
	if err := s.Migrate(true); err != nil {
		t.Fatal(err)
	}
	newID := s.ID()
	if newID == id {
		t.Fatal("Migrate must change the id")
	}
	if _, err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := handler.Read(ctx, id); raw != nil {
		t.Fatal("old session must be destroyed")
	}
	if NewSession(ctx, handler, "SESSID", newID, time.Hour).GetString("user") != "alice" {
		t.Fatal("data must follow the new id")
	}

	// Session fixation: an id chosen by the client is never adopted.
	forged := strings.Repeat("A", 43)
	fixed := NewSession(ctx, handler, "SESSID", forged, time.Hour)
	fixed.Set("x", 1)
	if fixed.ID() == forged {
		t.Fatal("a client-chosen id must be replaced")
	}
	for _, evil := range []string{"../../etc/passwd", "a/b", "short", strings.Repeat("a", 200), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\x00"} {
		if ValidSessionID(evil) {
			t.Errorf("%q must not be a valid id", evil)
		}
		if err := handler.Write(ctx, evil, []byte("x"), time.Hour); err == nil {
			t.Errorf("Write(%q) must fail", evil)
		}
	}

	// Expiry.
	setNow(now.Add(2 * time.Hour))
	expired := NewSession(ctx, handler, "SESSID", newID, time.Hour)
	if expired.Has("user") || expired.ID() == newID {
		t.Fatal("an expired session must start empty with a new id")
	}

	// Logout.
	setNow(now)
	s = NewSession(ctx, handler, "SESSID", "", time.Hour)
	s.Set("user", "bob")
	if _, err := s.Save(); err != nil {
		t.Fatal(err)
	}
	bobID := s.ID()
	s = NewSession(ctx, handler, "SESSID", bobID, time.Hour)
	if err := s.Invalidate(); err != nil {
		t.Fatal(err)
	}
	if send, err := s.Save(); !send || err != nil {
		t.Fatalf("Save after Invalidate = %v, %v", send, err)
	}
	if raw, _ := handler.Read(ctx, bobID); raw != nil || s.Has("user") {
		t.Fatal("Invalidate must destroy the data")
	}
}

func TestMemorySessionHandler(t *testing.T) {
	h := NewMemorySessionHandler()
	testSessionHandler(t, h, func(now time.Time) { h.now = func() time.Time { return now } })
}

func TestFileSessionHandler(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	h := NewFileSessionHandler(dir)
	testSessionHandler(t, h, func(now time.Time) { h.now = func() time.Time { return now } })

	// Corrupted file: the visitor gets a fresh session and the error is reported.
	id := strings.Repeat("b", 43)
	if err := os.WriteFile(filepath.Join(dir, "sess_"+id), joinExpiry(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), []byte("not gob")), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewSession(context.Background(), h, "SESSID", id, time.Hour)
	s.Set("k", "v")
	if s.ID() == id {
		t.Fatal("a corrupted session must get a new id")
	}
	if _, err := s.Save(); err == nil || !strings.Contains(err.Error(), "cannot decode the session") {
		t.Fatalf("the decode error must be reported, got %v", err)
	}

	h.now = func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	removed, err := h.GC()
	if err != nil || removed == 0 {
		t.Fatalf("GC = %d, %v", removed, err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Fatalf("%d files left after GC", len(left))
	}
	if n, err := NewFileSessionHandler(filepath.Join(dir, "absent")).GC(); n != 0 || err != nil {
		t.Fatalf("GC on a missing dir = %d, %v", n, err)
	}
}

func TestSessionRejectsUnregisteredTypes(t *testing.T) {
	type custom struct{ N int }
	s := NewSession(context.Background(), NewMemorySessionHandler(), "S", "", time.Hour)
	s.Set("c", custom{1})
	if _, err := s.Save(); err == nil || !strings.Contains(err.Error(), "RegisterSessionType") {
		t.Fatalf("err = %v", err)
	}
}

func TestRequestSessionAccess(t *testing.T) {
	r := NewRequest(httptest.NewRequest("GET", "/", nil))
	if r.HasSession() || r.CurrentSession() != nil {
		t.Fatal("no session expected")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Session() without sessions enabled must panic")
			}
		}()
		r.Session()
	}()
	created := 0
	r.SetSessionFactory(func() *Session {
		created++
		return NewSession(r.Context(), NewMemorySessionHandler(), "S", "", time.Hour)
	})
	if !r.HasSession() || r.CurrentSession() != nil {
		t.Fatal("factory set, nothing created yet")
	}
	if r.Session() != r.Session() || created != 1 {
		t.Fatal("the session is created once")
	}
}
