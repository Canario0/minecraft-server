package present

import (
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestOlderVersion(t *testing.T) {
	for _, tt := range []struct {
		service, cli string
		want         bool
	}{
		{"1.2.3", "1.2.4", true}, {"v1.2.3", "1.10.0", true}, {"1.9.0", "v2.0.0", true},
		{"1.2.3", "1.2.3", false}, {"v1.2.3", "1.2.3", false}, {"1.3.0", "1.2.9", false}, {"1.10.0", "1.9.0", false},
		{"dev", "1.2.3", false}, {"1.2.3", "dev", false}, {"", "1.2.3", false}, {"1.2.3", "bbe96c2", false},
		{"v1.2.3", "v1.2.3-4-gbbe96c2", false}, {"v1.2.3", "v1.2.4-dirty", false}, {"v1.2.3-4-gbbe96c2", "v1.2.4", false},
		{"1.2", "1.3", false}, {"1.2.3", "1.2.-4", false}, {"1.2.3", "1.2.+4", false}, {"1.2.3", "1.2.99999999999999999999", false},
	} {
		if got := OlderVersion(tt.service, tt.cli); got != tt.want {
			t.Errorf("%s and %s: %v", tt.service, tt.cli, got)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Hour: "0s", 59 * time.Second: "59s", time.Minute: "1m", 59*time.Minute + 59*time.Second: "59m",
		time.Hour: "1h", 25*time.Hour + time.Minute: "1d 1h", 48 * time.Hour: "2d", 400 * 24 * time.Hour: "400d",
	} {
		if got := Duration(d, ""); got != want {
			t.Errorf("%v: %s", d, got)
		}
	}
	if got := Duration(76*time.Hour, " "); got != "3 d 4 h" {
		t.Errorf("with spaces: %s", got)
	}
}

// Something is never shown as nothing.
func TestGigabytes(t *testing.T) {
	for n, want := range map[uint64]string{
		6 << 30: "6", 31 * (1 << 30) / 10: "3,1", 512 << 20: "0,5", 5 << 20: "<0,1", 1: "<0,1", 0: "0",
	} {
		if got := Gigabytes(i18n.New("es"), n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}
