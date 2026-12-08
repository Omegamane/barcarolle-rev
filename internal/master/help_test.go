package master

import (
	"hash/crc32"
	"testing"
	"time"
)

// The client downloads a table only when its versionCode rises: every server start must publish a higher Help
// version than any before it, including the old crc32(base) ones.
func TestHelpVersionRises(t *testing.T) {
	a := helpVersionBump(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	b := helpVersionBump(time.Date(2026, 12, 8, 10, 1, 0, 0, time.UTC))
	if b <= a {
		t.Errorf("a later start: %d, not above %d", b, a)
	}
	for _, base := range []string{"http://10.0.2.2:8080", "http://127.0.0.1:8080"} {
		if old := int(crc32.ChecksumIEEE([]byte(base)) % 1_000_000); a <= old {
			t.Errorf("%d not above the old version for %s (%d)", a, base, old)
		}
	}
	if y := helpVersionBump(time.Date(2126, 1, 1, 0, 0, 0, 0, time.UTC)); y > 1<<31-1 {
		t.Errorf("2126: %d overflows int32", y)
	}
}
