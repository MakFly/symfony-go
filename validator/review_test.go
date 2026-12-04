package validator_test

import (
	"context"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/MakFly/symfony-go/validator"
)

// A NaN key cannot be looked up again in its map: the element must be read
// while iterating, not skipped and not dereferenced as a zero reflect.Value.
func TestMapWithNaNKeyIsValidated(t *testing.T) {
	t.Run("all", func(t *testing.T) {
		violations := validate(t, map[float64]int{math.NaN(): -1, 1: 5},
			validator.All{Constraints: []validator.Constraint{validator.Positive{}}})
		if got, want := paths(violations), []string{"[NaN]"}; !slices.Equal(got, want) {
			t.Fatalf("paths = %q, want %q", got, want)
		}
	})
	t.Run("valid", func(t *testing.T) {
		violations := validate(t, map[float64]reviewItem{math.NaN(): {}}, validator.Valid{})
		if got, want := paths(violations), []string{"[NaN].name"}; !slices.Equal(got, want) {
			t.Fatalf("paths = %q, want %q", got, want)
		}
	})
}

type reviewItem struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
}

func (i *reviewItem) Constraints(m *validator.Metadata) {
	m.Property(&i.Name, validator.NotBlank{})
}

// Decoding JSON gives every pointer its own address, in []*T as in a *string
// field of T: comparing the addresses would never find a duplicate.
func TestUniqueFollowsPointers(t *testing.T) {
	type optional struct{ Name *string }
	notUnique := []string{validator.CodeUniqueIsNotUnique}
	runCases(t, []testCase{
		{name: "equal pointer fields", value: []optional{{ptr("a")}, {ptr("a")}}, constraint: validator.Unique{}, want: notUnique},
		{name: "distinct pointer fields", value: []optional{{ptr("a")}, {ptr("b")}, {}}, constraint: validator.Unique{}},
		{name: "equal interface elements holding pointers", value: []any{ptr(1), ptr(1)}, constraint: validator.Unique{}, want: notUnique},
		{name: "types still differ", value: []any{ptr(1), 1, ptr(int64(1)), "1"}, constraint: validator.Unique{}},
		{name: "equal times", value: []time.Time{time.Unix(5, 0), time.Unix(5, 0)}, constraint: validator.Unique{}, want: notUnique},
		{name: "distinct times", value: []time.Time{time.Unix(5, 0), time.Unix(6, 0)}, constraint: validator.Unique{}},
		{name: "equal decoded times", value: []time.Time{parseTime(t, "2026-01-02T03:04:05+05:45"), parseTime(t, "2026-01-02T03:04:05+05:45")}, constraint: validator.Unique{}, want: notUnique},
		{name: "pointers to equal strings", value: []*string{ptr("a"), ptr("a")}, constraint: validator.Unique{}, want: notUnique},
		{name: "pointers to distinct strings", value: []*string{ptr("a"), ptr("b")}, constraint: validator.Unique{}},
		{name: "pointers to equal structs", value: []*reviewItem{{Name: "a"}, {Name: "a"}}, constraint: validator.Unique{}, want: notUnique},
		{name: "pointers to distinct structs", value: []*reviewItem{{Name: "a"}, {Name: "b"}}, constraint: validator.Unique{}},
		{name: "nil pointers", value: []*string{nil, nil}, constraint: validator.Unique{}, want: notUnique},
		{name: "nil and empty", value: []*string{nil, ptr("")}, constraint: validator.Unique{}},
		{
			name: "normalizer still receives the pointer", value: []*reviewItem{{Name: "a", Tags: []string{"x"}}, {Name: "a"}},
			constraint: validator.Unique{Normalizer: func(v any) any { return v.(*reviewItem).Name }}, want: notUnique,
		},
	})
}

func parseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// Elements that cannot be map keys (slices, maps, structs holding them) used
// to be compared pairwise: 30000 of them took tens of seconds.
func TestUniqueUnhashableElementsIsNotQuadratic(t *testing.T) {
	const n = 30000
	rows := make([][]int, n)
	objects := make([]any, n)
	for i := range n {
		rows[i] = []int{i, i + 1}
		objects[i] = map[string]any{"id": float64(i), "tags": []any{"a"}}
	}
	for name, value := range map[string]any{"slices": rows, "decoded json objects": objects} {
		start := time.Now()
		if violations := validate(t, value, validator.Unique{}); violations.Has() {
			t.Fatalf("%s: unexpected violations:\n%s", name, violations)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("%s: Unique took %s for %d elements", name, elapsed, n)
		}
	}
	rows[n-1] = []int{7, 8}
	if got := codes(validate(t, rows, validator.Unique{})); !slices.Equal(got, []string{validator.CodeUniqueIsNotUnique}) {
		t.Fatalf("duplicate slice not reported, codes = %q", got)
	}
}

// Unique must find exactly the duplicates reflect.DeepEqual finds, whatever
// the shape of the elements.
func TestUniqueMatchesDeepEqual(t *testing.T) {
	type inner struct {
		N    int
		F    float64
		list []string
	}
	shared := []float64{math.NaN()}
	var cyclic []any
	cyclic = []any{nil}
	cyclic[0] = cyclic
	selfMap := map[string]any{}
	selfMap["self"] = selfMap
	wrapper := map[string]any{"self": selfMap}
	pool := []any{
		[]int{1}, []int{1}, []int{1, 2}, []int(nil), []int{}, []string{"ab", "c"}, []string{"a", "bc"},
		map[string]any{"a": 1, "b": []any{1.0, "x"}}, map[string]any{"b": []any{1.0, "x"}, "a": 1}, map[string]any{"a": 1},
		map[string]int(nil), map[string]int{}, map[float64][]int{0.0: {1}}, map[float64][]int{math.Copysign(0, -1): {1}},
		[]float64{0}, []float64{math.Copysign(0, -1)}, []float64{math.NaN()}, shared, shared,
		inner{N: 1, list: []string{"a"}}, inner{N: 1, list: []string{"a"}}, inner{N: 2, list: []string{"a"}},
		ptr("a"), ptr("a"), ptr("b"), (*string)(nil), struct{ P *int }{ptr(1)}, struct{ P *int }{ptr(1)}, struct{ P any }{1}, struct{ P any }{1.0},
		time.Unix(1, 0), time.Unix(1, 0).UTC(), time.Unix(1, 0), [2]any{1, "a"}, [2]any{1, "a"}, "a", "a", 1, 1.0, math.NaN(), nil, nil,
		[]any{ptr(1)}, []any{ptr(1)}, []any{ptr(2)}, []any{nil}, []any{(*int)(nil)}, []any{int64(1)}, []any{1},
		[][]byte{[]byte("a")}, [][]byte{[]byte("a")}, []func(){nil}, []func(){nil}, []func(){func() {}},
		cyclic, cyclic, selfMap, wrapper, []any{[]any{[]any{1}}}, []any{[]any{[]any{2}}},
	}
	random := rand.New(rand.NewPCG(1, 2))
	for range 150 {
		list := make([]any, 2+random.IntN(6))
		for i := range list {
			list[i] = pool[random.IntN(len(pool))]
		}
		want := false
		for i := range list {
			for j := range i {
				want = want || reflect.DeepEqual(list[i], list[j])
			}
		}
		violations, err := validator.New().Validate(context.Background(), list, validator.Unique{})
		if err != nil {
			t.Fatal(err)
		}
		if violations.Has() != want {
			t.Fatalf("Unique reported a duplicate = %v, reflect.DeepEqual says %v for %#v", violations.Has(), want, list)
		}
	}
}

func TestJSONRejectsInvalidUTF8(t *testing.T) {
	invalid := []string{validator.CodeJSONInvalid}
	runCases(t, []testCase{
		{name: "string", value: "{\"a\":\"\xff\"}", constraint: validator.JSON{}, want: invalid},
		{name: "bytes", value: []byte("\"\xc3\x28\""), constraint: validator.JSON{}, want: invalid},
		{name: "valid multi-byte", value: `{"a":"é€😀"}`, constraint: validator.JSON{}},
	})
}

func TestURLRejectsInvalidUTF8(t *testing.T) {
	invalid := []string{validator.CodeURLInvalid}
	runCases(t, []testCase{
		{name: "path", value: "http://example.com/\xff", constraint: validator.URL{}, want: invalid},
		{name: "host", value: "http://ex\xc3\x28ample.com/", constraint: validator.URL{}, want: invalid},
		{name: "relative", value: "//example.com/\xff", constraint: validator.URL{RelativeProtocol: true}, want: invalid},
		{name: "valid multi-byte", value: "http://example.com/é€", constraint: validator.URL{}},
	})
}

// Symfony's Date uses checkdate(), which has no year 0. Time keeps accepting
// its values, although time.Parse gives them the year 0.
func TestDateRejectsYearZero(t *testing.T) {
	runCases(t, []testCase{
		{name: "year 0", value: "0000-01-01", constraint: validator.Date{}, want: []string{validator.CodeDateInvalidDate}},
		{name: "year 1", value: "0001-01-01", constraint: validator.Date{}},
		{name: "time", value: "00:00:00", constraint: validator.Time{}},
	})
}

// Symfony only tolerates the rounding error of a float divisor: a value next
// to a multiple of an integer is not a multiple of it.
func TestDivisibleByIntegerHasNoTolerance(t *testing.T) {
	notDivisible := []string{validator.CodeDivisibleByNotDivisible}
	runCases(t, []testCase{
		{name: "almost 5 by int", value: 4.9999999999999, constraint: validator.DivisibleBy{Value: 5}, want: notDivisible},
		{name: "almost 3 by uint", value: 2.9999999999999996, constraint: validator.DivisibleBy{Value: uint(1)}, want: notDivisible},
		{name: "exact float by int", value: 10.0, constraint: validator.DivisibleBy{Value: 5}},
		{name: "float divisor keeps its tolerance", value: 0.3, constraint: validator.DivisibleBy{Value: 0.1}},
		{name: "int by float divisor keeps its tolerance", value: 3, constraint: validator.DivisibleBy{Value: 0.1}},
	})
}
