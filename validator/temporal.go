package validator

import (
	"errors"
	"strings"
	"time"
)

// temporal is the shared implementation of Date, DateTime and Time.
type temporal struct {
	name          string
	layout        string
	defaultLayout string
	message       string
	formatCode    string
	dateCode      string
	timeCode      string
	// noYearZero rejects the year 0 with the default layout, as PHP's
	// checkdate() does.
	noYearZero bool
}

func (k temporal) validate(ctx *Context, value any) {
	if rv, ok := indirectValue(value); ok {
		if _, isTime := asTime(rv); isTime {
			// Already parsed, hence valid.
			return
		}
	}
	s, ok := text(ctx, k.name, value, nil)
	if !ok {
		return
	}
	layout := k.layout
	strict := layout == ""
	if strict {
		layout = k.defaultLayout
	}
	code := ""
	if strict && len(s) != len(layout) {
		// time.Parse accepts a one-digit hour and fractional seconds for the
		// default layouts; Symfony does not.
		code = k.formatCode
	} else if t, err := time.Parse(layout, s); err != nil {
		code = k.formatCode
		var parseErr *time.ParseError
		if errors.As(err, &parseErr) && strings.Contains(parseErr.Message, "out of range") {
			code = k.dateCode
			for _, unit := range []string{"hour", "minute", "second"} {
				if strings.Contains(parseErr.Message, unit) {
					code = k.timeCode
				}
			}
		}
	} else if strict && k.noYearZero && t.Year() == 0 {
		code = k.dateCode
	}
	if code == "" {
		return
	}
	ctx.BuildViolation(k.message).
		SetParameter("{{ value }}", FormatValue(s)).
		SetParameter("{{ format }}", FormatValue(layout)).
		SetCode(code).
		Add()
}

// Date requires a string holding a valid date, "2006-01-02" by default.
// Null, empty strings and time.Time values are ignored.
//
// Symfony: Assert\Date, whose format is Y-m-d.
type Date struct {
	// Message overrides "This value is not a valid date.".
	Message string
	// Layout is the expected time.Parse layout, time.DateOnly by default.
	Layout string
}

// Validate implements [Constraint].
func (c Date) Validate(value any, ctx *Context) {
	temporal{
		name:          "Date",
		layout:        c.Layout,
		defaultLayout: time.DateOnly,
		message:       messageOr(c.Message, "This value is not a valid date."),
		formatCode:    CodeDateInvalidFormat,
		dateCode:      CodeDateInvalidDate,
		timeCode:      CodeDateInvalidDate,
		noYearZero:    true,
	}.validate(ctx, value)
}

// DateTime requires a string holding a valid date and time, "2006-01-02
// 15:04:05" by default. Null, empty strings and time.Time values are ignored.
//
// Symfony: Assert\DateTime, whose default format is Y-m-d H:i:s.
type DateTime struct {
	// Message overrides "This value is not a valid datetime.".
	Message string
	// Layout is the expected time.Parse layout, time.DateTime by default. Use
	// time.RFC3339 for JSON timestamps.
	Layout string
}

// Validate implements [Constraint].
func (c DateTime) Validate(value any, ctx *Context) {
	temporal{
		name:          "DateTime",
		layout:        c.Layout,
		defaultLayout: time.DateTime,
		message:       messageOr(c.Message, "This value is not a valid datetime."),
		formatCode:    CodeDateTimeInvalidFormat,
		dateCode:      CodeDateTimeInvalidDate,
		timeCode:      CodeDateTimeInvalidTime,
	}.validate(ctx, value)
}

// Time requires a string holding a valid time of day, "15:04:05" by default.
// Null, empty strings and time.Time values are ignored.
//
// Symfony: Assert\Time, whose format is H:i:s; use the layout "15:04" for
// withSeconds: false.
type Time struct {
	// Message overrides "This value is not a valid time.".
	Message string
	// Layout is the expected time.Parse layout, time.TimeOnly by default.
	Layout string
}

// Validate implements [Constraint].
func (c Time) Validate(value any, ctx *Context) {
	temporal{
		name:          "Time",
		layout:        c.Layout,
		defaultLayout: time.TimeOnly,
		message:       messageOr(c.Message, "This value is not a valid time."),
		formatCode:    CodeTimeInvalidFormat,
		dateCode:      CodeTimeInvalidTime,
		timeCode:      CodeTimeInvalidTime,
	}.validate(ctx, value)
}
