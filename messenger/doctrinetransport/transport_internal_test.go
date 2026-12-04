package doctrinetransport

import (
	"testing"
	"time"
)

func TestAvailableAtNeverDeliversEarly(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 400_000_000, time.FixedZone("CET", 3600))
	for delay, want := range map[time.Duration]string{
		0:                        "2026-12-04 09:00:00",
		-time.Hour:               "2026-12-04 09:00:00",
		time.Millisecond:         "2026-12-04 09:00:01", // 09:00:00.401 rounds up
		600 * time.Millisecond:   "2026-12-04 09:00:01", // 09:00:01.000 exactly
		601 * time.Millisecond:   "2026-12-04 09:00:02",
		time.Minute:              "2026-12-04 09:01:01",
		time.Duration(1<<63 - 1): "2126-11-10 09:00:01", // capped, not overflowed
	} {
		created, available := availableAt(now, delay)
		if created.Format(timeLayout) != "2026-12-04 09:00:00" || available.Format(timeLayout) != want {
			t.Errorf("delay %v: created %s, available %s, want %s", delay, created.Format(timeLayout), available.Format(timeLayout), want)
		}
	}
}
