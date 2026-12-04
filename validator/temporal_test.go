package validator_test

import (
	"testing"
	"time"

	"github.com/MakFly/symfony-go/validator"
)

func TestDate(t *testing.T) {
	format := []string{validator.CodeDateInvalidFormat}
	date := []string{validator.CodeDateInvalidDate}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Date{}},
		{name: "empty", value: "", constraint: validator.Date{}},
		{name: "valid", value: "2026-12-04", constraint: validator.Date{}},
		{name: "pointer", value: ptr("2026-12-04"), constraint: validator.Date{}},
		{name: "leap day", value: "2024-02-29", constraint: validator.Date{}},
		{name: "time value", value: time.Now(), constraint: validator.Date{}},
		{name: "pointer to time value", value: ptr(time.Now()), constraint: validator.Date{}},
		{name: "not a leap year", value: "2023-02-29", constraint: validator.Date{}, want: date, message: "This value is not a valid date."},
		{name: "month 13", value: "2026-13-01", constraint: validator.Date{}, want: date},
		{name: "day 0", value: "2026-01-00", constraint: validator.Date{}, want: date},
		{name: "april 31", value: "2026-04-31", constraint: validator.Date{}, want: date},
		{name: "one-digit month", value: "2026-1-01", constraint: validator.Date{}, want: format},
		{name: "two-digit year", value: "26-01-01", constraint: validator.Date{}, want: format},
		{name: "slashes", value: "2026/01/01", constraint: validator.Date{}, want: format},
		{name: "with time", value: "2026-01-01 10:00:00", constraint: validator.Date{}, want: format},
		{name: "words", value: "tomorrow", constraint: validator.Date{}, want: format},
		{name: "trailing space", value: "2026-01-01 ", constraint: validator.Date{}, want: format},
		{name: "custom layout", value: "31/12/2026", constraint: validator.Date{Layout: "02/01/2006"}},
		{name: "custom layout, default format", value: "2026-12-31", constraint: validator.Date{Layout: "02/01/2006"}, want: format},
		{name: "custom message", value: "x", constraint: validator.Date{Message: "{{ value }} is not a date."}, want: format, message: `"x" is not a date.`},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "int", value: 20260101, constraint: validator.Date{}},
	})
}

func TestDateTime(t *testing.T) {
	format := []string{validator.CodeDateTimeInvalidFormat}
	date := []string{validator.CodeDateTimeInvalidDate}
	clock := []string{validator.CodeDateTimeInvalidTime}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.DateTime{}},
		{name: "empty", value: "", constraint: validator.DateTime{}},
		{name: "valid", value: "2026-12-04 23:59:59", constraint: validator.DateTime{}},
		{name: "midnight", value: "2026-12-04 00:00:00", constraint: validator.DateTime{}},
		{name: "time value", value: time.Now(), constraint: validator.DateTime{}},
		{name: "hour 24", value: "2026-12-04 24:00:00", constraint: validator.DateTime{}, want: clock, message: "This value is not a valid datetime."},
		{name: "minute 60", value: "2026-12-04 23:60:00", constraint: validator.DateTime{}, want: clock},
		{name: "second 60", value: "2026-12-04 23:59:60", constraint: validator.DateTime{}, want: clock},
		{name: "february 30", value: "2026-02-30 10:00:00", constraint: validator.DateTime{}, want: date},
		{name: "iso separator", value: "2026-12-04T23:59:59", constraint: validator.DateTime{}, want: format},
		{name: "one-digit hour", value: "2026-12-04 9:59:59", constraint: validator.DateTime{}, want: format},
		{name: "fractional seconds", value: "2026-12-04 23:59:59.5", constraint: validator.DateTime{}, want: format},
		{name: "date only", value: "2026-12-04", constraint: validator.DateTime{}, want: format},
		{name: "rfc 3339", value: "2026-12-04T23:59:59Z", constraint: validator.DateTime{Layout: time.RFC3339}},
		{name: "rfc 3339 with offset", value: "2026-12-04T23:59:59+02:00", constraint: validator.DateTime{Layout: time.RFC3339}},
		{name: "rfc 3339, default format", value: "2026-12-04 23:59:59", constraint: validator.DateTime{Layout: time.RFC3339}, want: format},
	})
}

func TestTime(t *testing.T) {
	format := []string{validator.CodeTimeInvalidFormat}
	clock := []string{validator.CodeTimeInvalidTime}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.Time{}},
		{name: "empty", value: "", constraint: validator.Time{}},
		{name: "valid", value: "23:59:59", constraint: validator.Time{}},
		{name: "midnight", value: "00:00:00", constraint: validator.Time{}},
		{name: "hour 24", value: "24:00:00", constraint: validator.Time{}, want: clock, message: "This value is not a valid time."},
		{name: "minute 60", value: "23:60:00", constraint: validator.Time{}, want: clock},
		{name: "without seconds", value: "23:59", constraint: validator.Time{}, want: format},
		{name: "one-digit hour", value: "9:00:00", constraint: validator.Time{}, want: format},
		{name: "words", value: "noon", constraint: validator.Time{}, want: format},
		{name: "layout without seconds", value: "23:59", constraint: validator.Time{Layout: "15:04"}},
		{name: "layout without seconds, with seconds", value: "23:59:59", constraint: validator.Time{Layout: "15:04"}, want: format},
	})
}
