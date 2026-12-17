package loader

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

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

	_, err = NewClient("test").readAll(context.Background(), raw, 1024)
	m := saysNoSystemText(t, err, raw)
	if m.Key != "loader.fetch_failed" || len(m.Args) != 2 || m.Args[1] != "os.refused" {
		t.Errorf("got %+v, want loader.fetch_failed with os.refused", m)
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
		{"no DNS", wrap(&net.DNSError{Err: "server misbehaving", Name: "meta.fabricmc.net", Server: "127.0.0.53:53"}), "loader.no_host", ""},
		{"unknown host", wrap(&net.DNSError{Err: "no such host", Name: "meta.fabricmc.net", IsNotFound: true}), "loader.no_host", ""},
		{"certificate", &url.Error{Op: "Get", URL: raw, Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, "loader.tls", ""},
		{"hostname", &url.Error{Op: "Get", URL: raw, Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "x"}}, "loader.tls", ""},
		{"not TLS", &url.Error{Op: "Get", URL: raw, Err: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}}, "loader.tls", ""},
		{"redirects", &url.Error{Op: "Get", URL: raw, Err: errTooManyRedirects}, "loader.redirects", ""},
		{"refused", wrap(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "loader.fetch_failed", "os.refused"},
		{"reset", wrap(os.NewSyscallError("read", syscall.ECONNRESET)), "loader.fetch_failed", "os.reset"},
		{"no network", wrap(os.NewSyscallError("connect", syscall.ENETUNREACH)), "loader.fetch_failed", "os.no_network"},
		{"no route", wrap(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "loader.fetch_failed", "os.no_route"},
		{"timed out", wrap(os.NewSyscallError("connect", syscall.ETIMEDOUT)), "loader.fetch_failed", "os.timed_out"},
		{"other errno", wrap(os.NewSyscallError("connect", syscall.EPROTO)), "loader.fetch_failed", ""},
		{"no words", &url.Error{Op: "Get", URL: raw, Err: errors.New("http2: something odd")}, "loader.no_connection", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := NewClient("test").netErr(context.Background(), raw, c.err, false)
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
