package backup

import "testing"

// A backup never fills the disk: it leaves the greater of a tenth of it and 2 GiB.
func TestReserve(t *testing.T) {
	for total, want := range map[uint64]uint64{
		0: 2 << 30, 10 << 30: 2 << 30, 20 << 30: 2 << 30, 100 << 30: 10 << 30,
	} {
		if got := Reserve(total); got != want {
			t.Errorf("Reserve(%d) = %d, want %d", total, got, want)
		}
	}
}

func TestFreeSpace(t *testing.T) {
	free, total, err := FreeSpace(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Errorf("free %d of %d: %v", free, total, err)
	}
	if _, _, err := FreeSpace("/does/not/exist"); err == nil {
		t.Error("no error for a folder that is not there")
	}
}
