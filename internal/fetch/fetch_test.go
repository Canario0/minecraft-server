// SPDX-License-Identifier: GPL-3.0-only

package fetch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// saysNoSystemText fails unless err is an *i18n.Error whose words all come from the
// catalogues: the address or its host, or reasons that are translated.
func saysNoSystemText(t *testing.T, err error, raw string) i18n.Message {
	t.Helper()
	var e *i18n.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %T %v, want an *i18n.Error", err, err)
	}
	u, _ := url.Parse(raw)
	for _, a := range e.Msg.Args {
		if a != raw && a != u.Hostname() && !i18n.IsReason(a) {
			t.Errorf("%s has the argument %q, which is not translated", e.Msg.Key, a)
		}
	}
	for _, lang := range []string{"es", "en"} {
		text := i18n.New(lang).M(e.Msg)
		for _, raw := range []string{"dial", "tcp", "lookup", "x509", "tls:", "Get \""} {
			if strings.Contains(text, raw) {
				t.Errorf("%s: %q has the words of the system %q", lang, text, raw)
			}
		}
	}
	return e.Msg
}

func TestAClosedPortIsSaidInTheWordsOfThePerson(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	raw := "http://" + l.Addr().String() + "/versions.json"
	l.Close() // nothing listens there now

	_, err = (&Client{Version: "test"}).Bytes(context.Background(), raw, 1024)
	m := saysNoSystemText(t, err, raw)
	if m.Key != "fetch.fetch_failed" || len(m.Args) != 2 || m.Args[1] != "os.refused" {
		t.Errorf("got %+v, want fetch.fetch_failed with os.refused", m)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("the error does not keep its cause for the log: %v", err)
	}
	if !strings.Contains(err.(interface{ Detail() string }).Detail(), "refused") {
		t.Errorf("the detail for the log does not say what the system said: %q", err.(interface{ Detail() string }).Detail())
	}
}

func TestNetworkErrorsAreSaidInTheWordsOfThePerson(t *testing.T) {
	const raw = "https://meta.fabricmc.net/v2/versions/game"
	wrap := func(err error) error {
		return &url.Error{Op: "Get", URL: raw, Err: &net.OpError{Op: "dial", Net: "tcp", Err: err}}
	}
	for _, c := range []struct {
		name string
		err  error
		key  string
		arg  string // the second argument, if any
	}{
		{"no DNS", wrap(&net.DNSError{Err: "server misbehaving", Name: "meta.fabricmc.net", Server: "127.0.0.53:53"}), "fetch.no_host", ""},
		{"unknown host", wrap(&net.DNSError{Err: "no such host", Name: "meta.fabricmc.net", IsNotFound: true}), "fetch.no_host", ""},
		{"certificate", &url.Error{Op: "Get", URL: raw, Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, "fetch.tls", ""},
		{"hostname", &url.Error{Op: "Get", URL: raw, Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "x"}}, "fetch.tls", ""},
		{"not TLS", &url.Error{Op: "Get", URL: raw, Err: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}}, "fetch.tls", ""},
		{"redirects", &url.Error{Op: "Get", URL: raw, Err: errTooManyRedirects}, "fetch.redirects", ""},
		{"refused", wrap(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "fetch.fetch_failed", "os.refused"},
		{"reset", wrap(os.NewSyscallError("read", syscall.ECONNRESET)), "fetch.fetch_failed", "os.reset"},
		{"no network", wrap(os.NewSyscallError("connect", syscall.ENETUNREACH)), "fetch.fetch_failed", "os.no_network"},
		{"no route", wrap(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "fetch.fetch_failed", "os.no_route"},
		{"timed out", wrap(os.NewSyscallError("connect", syscall.ETIMEDOUT)), "fetch.fetch_failed", "os.timed_out"},
		{"other errno", wrap(os.NewSyscallError("connect", syscall.EPROTO)), "fetch.fetch_failed", ""},
		{"no words", &url.Error{Op: "Get", URL: raw, Err: errors.New("http2: something odd")}, "fetch.no_connection", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := (&Client{Version: "test"}).netErr(context.Background(), raw, c.err, false)
			m := saysNoSystemText(t, err, raw)
			if m.Key != c.key || c.arg != "" && (len(m.Args) < 2 || m.Args[1] != c.arg) {
				t.Errorf("got %+v, want %s %s", m, c.key, c.arg)
			}
			if d := err.(interface{ Detail() string }).Detail(); d != c.err.Error() {
				t.Errorf("the detail for the log is %q, want %q", d, c.err.Error())
			}
		})
	}
}

type doc struct{ A int }

func TestPostJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			!strings.HasPrefix(r.Header.Get("User-Agent"), "mcsctl/test (") || string(body) != `{"q":"x"}` {
			t.Errorf("got %s %q %q %q", r.Method, r.Header.Get("Content-Type"), r.Header.Get("User-Agent"), body)
		}
		w.Write([]byte(`{"a":1}`))
	}))
	defer srv.Close()
	var v doc
	c := &Client{Version: "test"}
	if err := c.PostJSON(context.Background(), srv.URL, map[string]string{"q": "x"}, &v); err != nil || v.A != 1 {
		t.Fatalf("v = %+v, err = %v", v, err)
	}
}

func TestPostJSONResponseIsCapped(t *testing.T) {
	defer func(old int64) { MaxJSON = old }(MaxJSON)
	MaxJSON = 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat(" ", int(MaxJSON)+1)))
	}))
	defer srv.Close()
	err := (&Client{}).PostJSON(context.Background(), srv.URL, 1, &doc{})
	if m := saysNoSystemText(t, err, srv.URL); m.Key != "fetch.too_big" {
		t.Errorf("got %+v", m)
	}
}

func TestPostJSONGivesUpOnASilentServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // so that the server notices the client leaving
		<-r.Context().Done()
	}))
	defer srv.Close()
	begin := time.Now()
	err := (&Client{IdleTimeout: 50 * time.Millisecond}).PostJSON(context.Background(), srv.URL, 1, &doc{})
	if m := saysNoSystemText(t, err, srv.URL); m.Key != "fetch.timeout" || time.Since(begin) > 2*time.Second {
		t.Errorf("got %+v after %s", m, time.Since(begin))
	}
}

func TestPostJSONRefusesPlainHTTP(t *testing.T) {
	err := (&Client{}).PostJSON(context.Background(), "http://example.com", 1, &doc{})
	if m := saysNoSystemText(t, err, "http://example.com"); m.Key != "fetch.insecure_url" {
		t.Errorf("got %+v", m)
	}
}

func TestStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{}
	_, err := c.Bytes(context.Background(), srv.URL+"/gone", 10)
	if got := Status(err); got != http.StatusNotFound {
		t.Errorf("Status = %d, want 404 (err %v)", got, err)
	}
	for _, err := range []error{nil, errors.New("x"), fail("fetch.timeout", srv.URL)} {
		if got := Status(err); got != 0 {
			t.Errorf("Status(%v) = %d, want 0", err, got)
		}
	}
}

// Only https is safe, and plain http only within the machine.
func TestCheckURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://example.com/a":  true,
		"https://8.8.8.8/a":      true,
		"http://localhost:80/a":  true,
		"http://127.0.0.1:80/a":  true,
		"http://[::1]:80/a":      true,
		"http://8.8.8.8/a":       false,
		"http://10.0.0.1/a":      false,
		"http://example.com/a":   false,
		"http://localhost.com/a": false,
		"ftp://127.0.0.1/a":      false,
		"file:///etc/passwd":     false,
		"https://":               false,
		"https://:443/a":         false,
		"https://a b/":           false,
		"//example.com/a":        false,
		"":                       false,
	} {
		if err := CheckURL(raw); (err == nil) != ok {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestBytesAcceptsTheMostAndNotOneMore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "12345") }))
	defer srv.Close()
	c := &Client{Version: "test"}
	if data, err := c.Bytes(t.Context(), srv.URL, 5); err != nil || string(data) != "12345" {
		t.Errorf("5 of 5: %q %v", data, err)
	}
	_, err := c.Bytes(t.Context(), srv.URL, 4)
	if m := saysNoSystemText(t, err, srv.URL); m.Key != "fetch.too_big" {
		t.Errorf("5 of 4: %+v", m)
	}
}

// A server that begins an answer and stops is told apart from one that cuts it.
func TestAnAnswerThatStops(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		io.WriteString(w, "123")
		w.(http.Flusher).Flush()
		if r.URL.Path == "/silent" {
			<-stop
		}
	}))
	defer srv.Close()
	defer close(stop)
	for path, idle := range map[string]time.Duration{"/silent": 50 * time.Millisecond, "/cut": 30 * time.Second} {
		_, err := (&Client{Version: "test", IdleTimeout: idle}).Bytes(t.Context(), srv.URL+path, 100)
		if m := saysNoSystemText(t, err, srv.URL+path); (m.Key == "fetch.timeout") != (path == "/silent") {
			t.Errorf("%s: %+v", path, m)
		}
	}
}
