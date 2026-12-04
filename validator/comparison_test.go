package validator_test

import (
	"math"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/validator"
)

type celsius float64

func TestOrderedComparisons(t *testing.T) {
	gt := []string{validator.CodeGreaterThanTooLow}
	gte := []string{validator.CodeGreaterThanOrEqualTooLow}
	lt := []string{validator.CodeLessThanTooHigh}
	lte := []string{validator.CodeLessThanOrEqualTooHigh}

	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	later := noon.Add(time.Second)
	// The same instant as noon, in another zone.
	noonInParis := noon.In(time.FixedZone("CET", 3600))

	const big = int64(1<<53 + 1) // not representable as a float64

	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.GreaterThan{Value: 5}},
		{name: "nil pointer is ignored", value: (*int)(nil), constraint: validator.GreaterThan{Value: 5}},
		{name: "nil pointer compared value disables the constraint", value: 1, constraint: validator.GreaterThan{Value: (*int)(nil)}},

		{name: "gt/above", value: 6, constraint: validator.GreaterThan{Value: 5}},
		{name: "gt/equal", value: 5, constraint: validator.GreaterThan{Value: 5}, want: gt, message: "This value should be greater than 5."},
		{name: "gt/below", value: 4, constraint: validator.GreaterThan{Value: 5}, want: gt},
		{name: "gt/pointer", value: ptr(4), constraint: validator.GreaterThan{Value: 5}, want: gt},
		{name: "gt/pointer compared value", value: 4, constraint: validator.GreaterThan{Value: ptr(5)}, want: gt},
		{name: "gt/int8 against int", value: int8(6), constraint: validator.GreaterThan{Value: 5}},
		{name: "gt/uint against int", value: uint(6), constraint: validator.GreaterThan{Value: 5}},
		{name: "gt/float against int", value: 5.5, constraint: validator.GreaterThan{Value: 5}},
		{name: "gt/float below int", value: 4.9, constraint: validator.GreaterThan{Value: 5}, want: gt},
		{name: "gt/int against float", value: 5, constraint: validator.GreaterThan{Value: 4.5}},
		{name: "gt/named float", value: celsius(36.6), constraint: validator.GreaterThan{Value: 37}, want: gt},
		{name: "gt/max uint64 against negative int", value: uint64(math.MaxUint64), constraint: validator.GreaterThan{Value: -1}},
		{name: "gt/negative int against uint", value: -1, constraint: validator.GreaterThan{Value: uint64(0)}, want: gt},
		{name: "gt/max uint64 against max int64", value: uint64(math.MaxUint64), constraint: validator.GreaterThan{Value: int64(math.MaxInt64)}},
		{name: "gt/large int is not rounded to float", value: big, constraint: validator.GreaterThan{Value: float64(1 << 53)}},
		{name: "gt/large float against large int", value: float64(1 << 53), constraint: validator.GreaterThan{Value: big}, want: gt},
		{name: "gt/infinity", value: math.Inf(1), constraint: validator.GreaterThan{Value: int64(math.MaxInt64)}},
		{name: "gt/NaN", value: math.NaN(), constraint: validator.GreaterThan{Value: 0}, want: gt},
		{name: "gt/strings", value: "b", constraint: validator.GreaterThan{Value: "a"}},
		{name: "gt/strings below", value: "a", constraint: validator.GreaterThan{Value: "b"}, want: gt, message: `This value should be greater than "b".`},
		{name: "gt/named string", value: status("b"), constraint: validator.GreaterThan{Value: "a"}},
		{name: "gt/time", value: later, constraint: validator.GreaterThan{Value: noon}},
		{name: "gt/time equal in another zone", value: noonInParis, constraint: validator.GreaterThan{Value: noon}, want: gt, message: "This value should be greater than 2026-01-01 12:00:00."},
		{name: "gt/pointer to time", value: &later, constraint: validator.GreaterThan{Value: &noon}},
		{name: "gt/duration", value: 2 * time.Second, constraint: validator.GreaterThan{Value: time.Second}},
		{name: "gt/duration message", value: time.Second, constraint: validator.GreaterThan{Value: time.Minute}, want: gt, message: "This value should be greater than 1m0s."},

		{name: "gte/equal", value: 5, constraint: validator.GreaterThanOrEqual{Value: 5}},
		{name: "gte/below", value: 4, constraint: validator.GreaterThanOrEqual{Value: 5}, want: gte, message: "This value should be greater than or equal to 5."},
		{name: "gte/time equal in another zone", value: noonInParis, constraint: validator.GreaterThanOrEqual{Value: noon}},
		{name: "gte/NaN", value: math.NaN(), constraint: validator.GreaterThanOrEqual{Value: 0}, want: gte},

		{name: "lt/below", value: 4, constraint: validator.LessThan{Value: 5}},
		{name: "lt/equal", value: 5, constraint: validator.LessThan{Value: 5}, want: lt, message: "This value should be less than 5."},
		{name: "lt/negative int against uint", value: -1, constraint: validator.LessThan{Value: uint64(1)}},
		{name: "lt/float", value: 0.1 + 0.2, constraint: validator.LessThan{Value: 0.3}, want: lt},

		{name: "lte/equal", value: 5, constraint: validator.LessThanOrEqual{Value: 5}},
		{name: "lte/above", value: 5.01, constraint: validator.LessThanOrEqual{Value: 5}, want: lte, message: "This value should be less than or equal to 5."},
		{name: "lte/time", value: later, constraint: validator.LessThanOrEqual{Value: noon}, want: lte},
	})

	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "string against int", value: "6", constraint: validator.GreaterThan{Value: 5}},
		{name: "int against string", value: 6, constraint: validator.LessThan{Value: "5"}},
		{name: "time against int", value: noon, constraint: validator.GreaterThanOrEqual{Value: 5}},
		{name: "int against time", value: 5, constraint: validator.LessThanOrEqual{Value: noon}},
		{name: "bool", value: true, constraint: validator.GreaterThan{Value: 0}},
		{name: "slice", value: []int{1}, constraint: validator.GreaterThan{Value: 0}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "gt without value", value: 1, constraint: validator.GreaterThan{}},
		{name: "gt without value, even for nil", value: nil, constraint: validator.GreaterThan{}},
		{name: "identical without value, even for nil", value: nil, constraint: validator.NotIdenticalTo{}},
		{name: "divisible without value, even for nil", value: nil, constraint: validator.DivisibleBy{}},
		{name: "equal without value", value: 1, constraint: validator.EqualTo{}},
		{name: "identical without value", value: 1, constraint: validator.IdenticalTo{}},
	})
}

func TestEquality(t *testing.T) {
	notEqual := []string{validator.CodeEqualToNotEqual}
	isEqual := []string{validator.CodeNotEqualToIsEqual}
	notIdentical := []string{validator.CodeIdenticalToNotIdentical}
	isIdentical := []string{validator.CodeNotIdenticalToIsIdentical}

	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	noonInParis := noon.In(time.FixedZone("CET", 3600))
	type point struct{ X, Y int }

	runCases(t, []testCase{
		{name: "eq/nil is ignored", value: nil, constraint: validator.EqualTo{Value: 1}},
		{name: "eq/int", value: 1, constraint: validator.EqualTo{Value: 1}},
		{name: "eq/across kinds", value: int64(1), constraint: validator.EqualTo{Value: uint8(1)}},
		{name: "eq/int and float", value: 1, constraint: validator.EqualTo{Value: 1.0}},
		{name: "eq/different", value: 2, constraint: validator.EqualTo{Value: 1}, want: notEqual, message: "This value should be equal to 1."},
		{name: "eq/string", value: "a", constraint: validator.EqualTo{Value: "a"}},
		{name: "eq/named string", value: status("a"), constraint: validator.EqualTo{Value: "a"}},
		{name: "eq/empty string is compared", value: "", constraint: validator.EqualTo{Value: "a"}, want: notEqual, message: `This value should be equal to "a".`},
		{name: "eq/pointer", value: ptr("a"), constraint: validator.EqualTo{Value: ptr("a")}},
		{name: "eq/nothing equals a nil pointer", value: "a", constraint: validator.EqualTo{Value: (*string)(nil)}, want: notEqual, message: "This value should be equal to null."},
		{name: "neq/anything differs from a nil pointer", value: "a", constraint: validator.NotEqualTo{Value: (*string)(nil)}},
		{name: "eq/bool", value: true, constraint: validator.EqualTo{Value: true}},
		{name: "eq/bool different", value: false, constraint: validator.EqualTo{Value: true}, want: notEqual, message: "This value should be equal to true."},
		{name: "eq/time in another zone", value: noonInParis, constraint: validator.EqualTo{Value: noon}},
		{name: "eq/slice", value: []int{1, 2}, constraint: validator.EqualTo{Value: []int{1, 2}}},
		{name: "eq/slice different", value: []int{1, 2}, constraint: validator.EqualTo{Value: []int{2, 1}}, want: notEqual, message: "This value should be equal to array."},
		{name: "eq/struct", value: point{1, 2}, constraint: validator.EqualTo{Value: point{1, 2}}},
		{name: "eq/struct different", value: point{1, 2}, constraint: validator.EqualTo{Value: point{2, 1}}, want: notEqual},
		{name: "eq/string against int", value: "1", constraint: validator.EqualTo{Value: 1}, want: notEqual},
		{name: "eq/NaN", value: math.NaN(), constraint: validator.EqualTo{Value: math.NaN()}, want: notEqual, message: "This value should be equal to NAN."},

		{name: "neq/nil is ignored", value: nil, constraint: validator.NotEqualTo{Value: 1}},
		{name: "neq/different", value: 2, constraint: validator.NotEqualTo{Value: 1}},
		{name: "neq/equal", value: 1, constraint: validator.NotEqualTo{Value: 1}, want: isEqual, message: "This value should not be equal to 1."},
		{name: "neq/equal across kinds", value: 1.0, constraint: validator.NotEqualTo{Value: 1}, want: isEqual},
		{name: "neq/string against int", value: "1", constraint: validator.NotEqualTo{Value: 1}},
		{name: "neq/NaN", value: math.NaN(), constraint: validator.NotEqualTo{Value: 0}},
		{name: "neq/slice", value: []int{1}, constraint: validator.NotEqualTo{Value: []int{1}}, want: isEqual},

		{name: "identical/nil is ignored", value: nil, constraint: validator.IdenticalTo{Value: 1}},
		{name: "identical/same", value: 1, constraint: validator.IdenticalTo{Value: 1}},
		{name: "identical/pointer", value: ptr(1), constraint: validator.IdenticalTo{Value: 1}},
		{name: "identical/other kind", value: int64(1), constraint: validator.IdenticalTo{Value: 1}, want: notIdentical, message: "This value should be identical to int 1."},
		{name: "identical/named type", value: status("a"), constraint: validator.IdenticalTo{Value: "a"}, want: notIdentical, message: `This value should be identical to string "a".`},
		{name: "identical/other value", value: 2, constraint: validator.IdenticalTo{Value: 1}, want: notIdentical},
		{name: "identical/time in another zone", value: noonInParis, constraint: validator.IdenticalTo{Value: noon}},
		{name: "identical/nothing is identical to a nil pointer", value: 1, constraint: validator.IdenticalTo{Value: (*int)(nil)}, want: notIdentical},
		{name: "not identical/anything differs from a nil pointer", value: 1, constraint: validator.NotIdenticalTo{Value: (*int)(nil)}},

		{name: "not identical/other kind", value: int64(1), constraint: validator.NotIdenticalTo{Value: 1}},
		{name: "not identical/same", value: 1, constraint: validator.NotIdenticalTo{Value: 1}, want: isIdentical, message: "This value should not be identical to int 1."},
	})
}

func TestSign(t *testing.T) {
	positive := []string{validator.CodeGreaterThanTooLow}
	positiveOrZero := []string{validator.CodeGreaterThanOrEqualTooLow}
	negative := []string{validator.CodeLessThanTooHigh}
	negativeOrZero := []string{validator.CodeLessThanOrEqualTooHigh}
	runCases(t, []testCase{
		{name: "positive/nil", value: nil, constraint: validator.Positive{}},
		{name: "positive/one", value: 1, constraint: validator.Positive{}},
		{name: "positive/small float", value: 0.0001, constraint: validator.Positive{}},
		{name: "positive/zero", value: 0, constraint: validator.Positive{}, want: positive, message: "This value should be positive."},
		{name: "positive/unsigned zero", value: uint(0), constraint: validator.Positive{}, want: positive},
		{name: "positive/negative zero float", value: math.Copysign(0, -1), constraint: validator.Positive{}, want: positive},
		{name: "positive/negative", value: -1, constraint: validator.Positive{}, want: positive},
		{name: "positive/pointer", value: ptr(-1.5), constraint: validator.Positive{}, want: positive},
		{name: "positive/custom message", value: -1, constraint: validator.Positive{Message: "Above zero, got {{ value }}."}, want: positive, message: "Above zero, got -1."},

		{name: "positive or zero/zero", value: 0, constraint: validator.PositiveOrZero{}},
		{name: "positive or zero/negative", value: -0.5, constraint: validator.PositiveOrZero{}, want: positiveOrZero, message: "This value should be either positive or zero."},

		{name: "negative/minus one", value: -1, constraint: validator.Negative{}},
		{name: "negative/zero", value: 0, constraint: validator.Negative{}, want: negative, message: "This value should be negative."},
		{name: "negative/unsigned", value: uint(3), constraint: validator.Negative{}, want: negative},

		{name: "negative or zero/zero", value: 0, constraint: validator.NegativeOrZero{}},
		{name: "negative or zero/positive", value: 1, constraint: validator.NegativeOrZero{}, want: negativeOrZero, message: "This value should be either negative or zero."},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "string", value: "1", constraint: validator.Positive{}},
		{name: "time", value: time.Now(), constraint: validator.Negative{}},
	})
}

func TestDivisibleBy(t *testing.T) {
	notDivisible := []string{validator.CodeDivisibleByNotDivisible}
	runCases(t, []testCase{
		{name: "nil", value: nil, constraint: validator.DivisibleBy{Value: 5}},
		{name: "multiple", value: 10, constraint: validator.DivisibleBy{Value: 5}},
		{name: "zero is a multiple", value: 0, constraint: validator.DivisibleBy{Value: 5}},
		{name: "not a multiple", value: 10, constraint: validator.DivisibleBy{Value: 3}, want: notDivisible, message: "This value should be a multiple of 3."},
		{name: "negative value", value: -10, constraint: validator.DivisibleBy{Value: 5}},
		{name: "negative divisor", value: 10, constraint: validator.DivisibleBy{Value: -5}},
		{name: "min int64", value: int64(math.MinInt64), constraint: validator.DivisibleBy{Value: -1}},
		{name: "uint by int", value: uint64(math.MaxUint64), constraint: validator.DivisibleBy{Value: 5}},
		{name: "uint by int, not a multiple", value: uint64(math.MaxUint64), constraint: validator.DivisibleBy{Value: 2}, want: notDivisible},
		{name: "decimal fractions", value: 0.3, constraint: validator.DivisibleBy{Value: 0.1}},
		{name: "decimal fractions, not a multiple", value: 0.35, constraint: validator.DivisibleBy{Value: 0.1}, want: notDivisible},
		{name: "float by int", value: 7.5, constraint: validator.DivisibleBy{Value: 2}, want: notDivisible},
		{name: "int by float", value: 5, constraint: validator.DivisibleBy{Value: 2.5}},
		{name: "NaN", value: math.NaN(), constraint: validator.DivisibleBy{Value: 2.0}, want: notDivisible},
		{name: "infinite divisor", value: 4.0, constraint: validator.DivisibleBy{Value: math.Inf(1)}, want: notDivisible},
		{name: "nil pointer divisor disables the constraint", value: 3, constraint: validator.DivisibleBy{Value: (*int)(nil)}},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no divisor", value: 1, constraint: validator.DivisibleBy{}},
		{name: "zero divisor", value: 1, constraint: validator.DivisibleBy{Value: 0}},
		{name: "zero float divisor", value: 1, constraint: validator.DivisibleBy{Value: 0.0}},
		{name: "string divisor", value: 1, constraint: validator.DivisibleBy{Value: "2"}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "string", value: "10", constraint: validator.DivisibleBy{Value: 5}},
	})
}

func TestRange(t *testing.T) {
	tooLow := []string{validator.CodeRangeTooLow}
	tooHigh := []string{validator.CodeRangeTooHigh}
	notInRange := []string{validator.CodeRangeNotInRange}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

	runCases(t, []testCase{
		{name: "nil is ignored", value: nil, constraint: validator.Range{Min: validator.Num(18)}},
		{name: "nil pointer is ignored", value: (*int)(nil), constraint: validator.Range{Min: validator.Num(18)}},
		{name: "min boundary", value: 18, constraint: validator.Range{Min: validator.Num(18)}},
		{name: "below min", value: 17, constraint: validator.Range{Min: validator.Num(18)}, want: tooLow, message: "This value should be 18 or more."},
		{name: "pointer below min", value: ptr(17), constraint: validator.Range{Min: validator.Num(18)}, want: tooLow},
		{name: "plain bound", value: 17, constraint: validator.Range{Min: 18}, want: tooLow},
		{name: "max boundary", value: 65, constraint: validator.Range{Max: 65}},
		{name: "above max", value: 66, constraint: validator.Range{Max: 65}, want: tooHigh, message: "This value should be 65 or less."},
		{name: "zero is a real min", value: -1, constraint: validator.Range{Min: 0}, want: tooLow, message: "This value should be 0 or more."},
		{name: "zero is a real max", value: 1, constraint: validator.Range{Max: validator.Num(0)}, want: tooHigh},
		{name: "in range, lower boundary", value: 10, constraint: validator.Range{Min: 10, Max: 20}},
		{name: "in range, upper boundary", value: 20, constraint: validator.Range{Min: 10, Max: 20}},
		{name: "below range", value: 5, constraint: validator.Range{Min: 10, Max: 20}, want: notInRange, message: "This value should be between 10 and 20."},
		{name: "above range", value: 20.5, constraint: validator.Range{Min: 10, Max: 20}, want: notInRange},
		{name: "float bounds", value: 1.0, constraint: validator.Range{Min: 0.5, Max: 1.5}},
		{name: "float bounds, below", value: float32(0.25), constraint: validator.Range{Min: 0.5, Max: 1.5}, want: notInRange, message: "This value should be between 0.5 and 1.5."},
		{name: "NaN is out of range", value: math.NaN(), constraint: validator.Range{Min: 0, Max: 1}, want: notInRange},
		{name: "unsigned against negative min", value: uint8(0), constraint: validator.Range{Min: -5, Max: 5}},
		{name: "time in range", value: start.AddDate(0, 6, 0), constraint: validator.Range{Min: start, Max: end}},
		{name: "time out of range", value: end.AddDate(0, 0, 1), constraint: validator.Range{Min: start, Max: end}, want: notInRange, message: "This value should be between 2026-01-01 00:00:00 and 2026-12-31 00:00:00."},
		{name: "string bounds", value: "m", constraint: validator.Range{Min: "a", Max: "z"}},
		{name: "nil pointer bound is no bound", value: 5, constraint: validator.Range{Min: (*int)(nil), Max: 10}},
		{name: "only nil pointer bounds", value: 5, constraint: validator.Range{Min: (*int)(nil)}},
		{name: "text against numeric bounds", value: "abc", constraint: validator.Range{Min: 1}, want: []string{validator.CodeRangeInvalidCharacters}, message: "This value should be a valid number."},
		{name: "custom messages", value: 5, constraint: validator.Range{Min: 10, Max: 20, NotInRangeMessage: "{{ value }} is not in [{{ min }}, {{ max }}]."}, want: notInRange, message: "5 is not in [10, 20]."},
		{name: "custom min message", value: 5, constraint: validator.Range{Min: 10, MinMessage: "At least {{ limit }}."}, want: tooLow, message: "At least 10."},
	})
	runErrorCases[*validator.ConstraintDefinitionError](t, []errorCase{
		{name: "no bound", value: 5, constraint: validator.Range{}},
	})
	runErrorCases[*validator.UnexpectedTypeError](t, []errorCase{
		{name: "bool", value: true, constraint: validator.Range{Min: 1}},
		{name: "number against time bounds", value: 5, constraint: validator.Range{Min: start}},
		{name: "number against string bounds", value: 5, constraint: validator.Range{Max: "z"}},
	})
}
