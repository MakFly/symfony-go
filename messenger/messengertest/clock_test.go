package messengertest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestFakeClock(t *testing.T) {
	start := time.Date(2030, time.May, 1, 12, 0, 0, 0, time.UTC)
	clock := NewFakeClock(start)
	if !clock.Now().Equal(start) {
		t.Fatalf("Now = %v, want %v", clock.Now(), start)
	}

	if err := clock.Sleep(context.Background(), 90*time.Second); err != nil {
		t.Fatal(err)
	}
	clock.Advance(30 * time.Second)
	if err := clock.Sleep(context.Background(), -time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := clock.Now().Sub(start); got != 2*time.Minute {
		t.Errorf("clock moved by %v, want 2m: a negative sleep must not go back in time", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := clock.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("Sleep on a cancelled context = %v, want context.Canceled", err)
	}
	if got := clock.Now().Sub(start); got != 2*time.Minute {
		t.Errorf("a cancelled sleep advanced the clock to %v", got)
	}

	want := []time.Duration{90 * time.Second, -time.Hour}
	if got := clock.Sleeps(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sleeps = %v, want %v", got, want)
	}
}

func TestFakeClockZeroStart(t *testing.T) {
	clock := NewFakeClock(time.Time{})
	if clock.Now().IsZero() || clock.Now().UnixNano() <= 0 {
		t.Errorf("Now = %v, want a usable default instead of the zero time", clock.Now())
	}
}
