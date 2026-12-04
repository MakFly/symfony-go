package validator_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MakFly/symfony-go/validator"
)

type address struct {
	Street string  `json:"street"`
	City   string  `json:"city"`
	Zip    *string `json:"zip,omitempty"`
}

func (a *address) Constraints(m *validator.Metadata) {
	m.Property(&a.City, validator.NotBlank{})
	m.Property(&a.Zip, validator.Length{Exactly: 5})
}

type item struct {
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

func (i *item) Constraints(m *validator.Metadata) {
	m.Property(&i.Name, validator.NotBlank{})
	m.Property(&i.Price, validator.Positive{})
}

type signUp struct {
	Email    string           `json:"email"`
	Password string           `json:"password"`
	Age      *int             `json:"age"`
	Tags     []string         `json:"tags"`
	Address  address          `json:"address"`
	Billing  *address         `json:"billing"`
	Items    []item           `json:"items"`
	Extras   map[string]*item `json:"extras"`
	Hidden   string           `json:"-"`
	Untagged string
	secret   string
}

func (s *signUp) Constraints(m *validator.Metadata) {
	m.Property(&s.Email, validator.NotBlank{}, validator.Email{})
	m.Property(&s.Password, validator.NotBlank{}, validator.Length{Min: 12, Max: 4096})
	m.Property(&s.Age, validator.Range{Min: validator.Num(18)})
	m.Property(&s.Tags, validator.Count{Max: 3}, validator.All{Constraints: []validator.Constraint{validator.Length{Min: 2}}})
	m.Property(&s.Address, validator.Valid{})
	m.Property(&s.Billing, validator.Valid{})
	m.Property(&s.Items, validator.Valid{})
	m.Property(&s.Extras, validator.Valid{})
	m.Property(&s.Hidden, validator.Blank{})
	m.Property(&s.Untagged, validator.Blank{})
	m.Property(&s.secret, validator.Blank{})
	m.Class(validator.Callback{Func: func(ctx *validator.Context) {
		if s.Password != "" && s.Password == s.Email {
			ctx.BuildViolation("The password must differ from the email.").AtPath("password").SetCode("same-as-email").Add()
		}
	}})
}

func validSignUp() signUp {
	return signUp{
		Email:    "alice@example.com",
		Password: "correct horse battery",
		Age:      ptr(30),
		Tags:     []string{"go", "php"},
		Address:  address{City: "Paris", Zip: ptr("75001")},
		Billing:  &address{City: "Lyon"},
		Items:    []item{{Name: "book", Price: 12.5}},
		Extras:   map[string]*item{"gift": {Name: "pen", Price: 1}},
	}
}

func TestValidateStruct(t *testing.T) {
	invalid := signUp{
		Email:    "not-an-email",
		Password: "short",
		Age:      ptr(17),
		Tags:     []string{"go", "x", "php", "js"},
		Address:  address{Zip: ptr("7500")},
		Billing:  &address{City: "Lyon", Zip: ptr("690001")},
		Items:    []item{{Name: "book", Price: 12.5}, {Price: -1}},
		Extras:   map[string]*item{"b": {Name: "pen"}, "a": nil, "c": {Price: 3}},
		Hidden:   "h",
		Untagged: "u",
		secret:   "s",
	}
	want := []string{
		"email " + validator.CodeEmailInvalidFormat,
		"password " + validator.CodeLengthTooShort,
		"age " + validator.CodeRangeTooLow,
		"tags " + validator.CodeCountTooMany,
		"tags[1] " + validator.CodeLengthTooShort,
		"address.city " + validator.CodeNotBlankIsBlank,
		"address.zip " + validator.CodeLengthNotEqual,
		"billing.zip " + validator.CodeLengthNotEqual,
		"items[1].name " + validator.CodeNotBlankIsBlank,
		"items[1].price " + validator.CodeGreaterThanTooLow,
		"extras[b].price " + validator.CodeGreaterThanTooLow,
		"extras[c].name " + validator.CodeNotBlankIsBlank,
		"Hidden " + validator.CodeBlankNotBlank,
		"Untagged " + validator.CodeBlankNotBlank,
		"secret " + validator.CodeBlankNotBlank,
	}
	summarize := func(violations validator.ViolationList) []string {
		var out []string
		for _, v := range violations {
			out = append(out, v.PropertyPath+" "+v.Code)
		}
		return out
	}

	tests := []struct {
		name  string
		value any
		want  []string
	}{
		{name: "valid pointer", value: ptr(validSignUp())},
		{name: "valid value", value: validSignUp()},
		{name: "zero value", value: signUp{}, want: []string{
			"email " + validator.CodeNotBlankIsBlank,
			"password " + validator.CodeNotBlankIsBlank,
			"password " + validator.CodeLengthTooShort,
			"address.city " + validator.CodeNotBlankIsBlank,
		}},
		{name: "invalid pointer", value: &invalid, want: want},
		{name: "invalid value", value: invalid, want: want},
		{name: "pointer to pointer", value: ptr(&invalid), want: want},
		{name: "behind an interface", value: any(&invalid), want: want},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := summarize(validate(t, tt.value)); !slices.Equal(got, tt.want) {
				t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}

	t.Run("class constraint", func(t *testing.T) {
		s := validSignUp()
		s.Password = s.Email + "-and-more"
		if violations := validate(t, &s); violations.Has() {
			t.Fatalf("unexpected violations:\n%s", violations)
		}
		s.Email = "same.as.password@example.com"
		s.Password = s.Email
		violations := validate(t, &s)
		if len(violations) != 1 {
			t.Fatalf("got %d violations, want 1:\n%s", len(violations), violations)
		}
		v := violations[0]
		if v.PropertyPath != "password" || v.Code != "same-as-email" || v.Message != "The password must differ from the email." {
			t.Errorf("violation = %+v", v)
		}
		if v.InvalidValue != any(&s) {
			t.Errorf("InvalidValue = %v, want the validated struct", v.InvalidValue)
		}
		if _, ok := v.Constraint.(validator.Callback); !ok {
			t.Errorf("Constraint = %T, want a Callback", v.Constraint)
		}
	})
}

func TestValidateCollectionsOfStructs(t *testing.T) {
	bad := item{Price: 1}
	tests := []struct {
		name  string
		value any
		want  []string
	}{
		{name: "empty slice", value: []item{}},
		{name: "nil slice", value: []item(nil)},
		{name: "slice", value: []item{{Name: "ok", Price: 1}, bad}, want: []string{"[1].name"}},
		{name: "slice of pointers", value: []*item{nil, &bad}, want: []string{"[1].name"}},
		{name: "array", value: [1]item{bad}, want: []string{"[0].name"}},
		{name: "map of values", value: map[string]item{"k": bad}, want: []string{"[k].name"}},
		{name: "map with int keys", value: map[int]*item{7: &bad}, want: []string{"[7].name"}},
		{name: "slice of slices", value: [][]item{{}, {bad}}, want: []string{"[1][0].name"}},
		{name: "slice of any", value: []any{bad, "ignored", 3, nil, &bad}, want: []string{"[0].name", "[4].name"}},
		{name: "slice of scalars", value: []string{"a"}},
		{name: "struct without metadata", value: struct{ Name string }{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paths(validate(t, tt.value)); !slices.Equal(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateWithoutConstraintsRejectsOtherValues(t *testing.T) {
	var nilAny any
	tests := []struct {
		name  string
		value any
	}{
		{"nil", nil},
		{"nil interface", nilAny},
		{"nil pointer to struct", (*signUp)(nil)},
		{"string", "a"},
		{"int", 1},
		{"pointer to int", ptr(1)},
		{"func", func() {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validateError(t, tt.value)
		})
	}

	t.Run("explicit constraints accept nil", func(t *testing.T) {
		violations := validate(t, (*signUp)(nil), validator.NotNull{}, validator.Valid{})
		if got, want := codes(violations), []string{validator.CodeNotNullIsNull}; !slices.Equal(got, want) {
			t.Errorf("codes = %q, want %q", got, want)
		}
	})
	t.Run("explicit valid cascades", func(t *testing.T) {
		violations := validate(t, item{Price: 1}, validator.Valid{})
		if got, want := paths(violations), []string{"name"}; !slices.Equal(got, want) {
			t.Errorf("paths = %q, want %q", got, want)
		}
	})
	t.Run("explicit constraints do not cascade on their own", func(t *testing.T) {
		if violations := validate(t, item{}, validator.NotNull{}); violations.Has() {
			t.Errorf("unexpected violations:\n%s", violations)
		}
	})
	t.Run("valid on a scalar", func(t *testing.T) {
		err := validateError(t, "a", validator.Valid{})
		var unexpected *validator.UnexpectedTypeError
		if !errors.As(err, &unexpected) {
			t.Errorf("error = %v, want an UnexpectedTypeError", err)
		}
	})
}

// base is embedded by the types below; its constraints are promoted.
type base struct {
	ID string `json:"id"`
}

func (b *base) Constraints(m *validator.Metadata) {
	m.Property(&b.ID, validator.NotBlank{})
}

type promoted struct {
	base
	Role string `json:"role"`
}

type extended struct {
	base
	Role string `json:"role"`
}

func (e *extended) Constraints(m *validator.Metadata) {
	e.base.Constraints(m)
	m.Property(&e.Role, validator.NotBlank{})
	m.Property(&e.ID, validator.Length{Min: 3})
}

type embeddedPointer struct {
	*base
	Role string `json:"role"`
}

func (e *embeddedPointer) Constraints(m *validator.Metadata) {
	if e.base != nil {
		m.Property(&e.ID, validator.NotBlank{})
	}
	m.Property(&e.base, validator.NotNull{})
}

type taggedEmbedding struct {
	base `json:"base"`
}

func (e *taggedEmbedding) Constraints(m *validator.Metadata) {
	m.Property(&e.ID, validator.NotBlank{})
	m.Property(&e.base, validator.Valid{})
}

type inlineCascade struct {
	base
}

func (e *inlineCascade) Constraints(m *validator.Metadata) {
	m.Property(&e.base, validator.Valid{})
}

type nestedFields struct {
	Address address `json:"address"`
	Point   struct {
		X, Y int
	} `json:"point"`
}

func (n *nestedFields) Constraints(m *validator.Metadata) {
	m.Property(&n.Address.City, validator.NotBlank{})
	m.Property(&n.Point.Y, validator.Positive{})
	// The struct and its first field share an address: the type tells them apart.
	m.Property(&n.Address.Street, validator.NotBlank{})
	m.Property(&n.Address, validator.NotNull{})
}

func TestPropertyPathsOfEmbeddedAndNestedFields(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  []string
	}{
		{name: "promoted constraints", value: &promoted{}, want: []string{"id"}},
		{name: "promoted constraints, valid", value: &promoted{base: base{ID: "1"}}},
		{name: "extended constraints", value: &extended{base: base{ID: "ab"}}, want: []string{"role", "id"}},
		{name: "embedded pointer", value: &embeddedPointer{base: &base{}}, want: []string{"id"}},
		// An embedded struct without a json name is inlined, like its fields.
		{name: "nil embedded pointer", value: &embeddedPointer{}, want: []string{""}},
		{name: "embedding with a json name", value: &taggedEmbedding{}, want: []string{"base.id", "base.id"}},
		{name: "cascade into an inlined embedding", value: &inlineCascade{}, want: []string{"id"}},
		{name: "fields of a nested struct", value: &nestedFields{}, want: []string{"address.city", "point.Y", "address.street"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := paths(validate(t, tt.value)); !slices.Equal(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
		})
	}
}

type valueReceiver struct{ Name string }

func (v valueReceiver) Constraints(m *validator.Metadata) {
	m.Property(&v.Name, validator.NotBlank{})
}

type badMetadata struct {
	Name  string
	Other *badMetadata
	arg   any
}

func (b *badMetadata) Constraints(m *validator.Metadata) {
	m.Property(b.arg, validator.NotBlank{}).Property(&b.Name, validator.NotBlank{}).Class(validator.Valid{})
}

func TestInvalidPropertyPointers(t *testing.T) {
	local := "local"
	other := &badMetadata{}
	tests := []struct {
		name  string
		value any
	}{
		{"value receiver", valueReceiver{}},
		{"pointer to a value receiver", &valueReceiver{}},
		{"pointer to a local variable", &badMetadata{arg: &local}},
		{"pointer to a field of another instance", &badMetadata{arg: &other.Name}},
		{"pointer through a pointer field", &badMetadata{Other: other, arg: &other.Name}},
		{"nil", &badMetadata{}},
		{"nil pointer", &badMetadata{arg: (*string)(nil)}},
		{"not a pointer", &badMetadata{arg: "Name"}},
		{"pointer to the struct itself", func() any { b := &badMetadata{}; b.arg = b; return b }()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateError(t, tt.value)
			var metadataErr *validator.MetadataError
			if !errors.As(err, &metadataErr) {
				t.Fatalf("error = %v (%T), want a MetadataError", err, err)
			}
			if metadataErr.Type == nil || metadataErr.Type.Kind() != reflect.Struct {
				t.Errorf("MetadataError.Type = %v, want the struct type", metadataErr.Type)
			}
		})
	}

	t.Run("nested struct reports its path", func(t *testing.T) {
		type wrapper struct{ Items []*badMetadata }
		value := []wrapper{{Items: []*badMetadata{{arg: &local}}}}
		// wrapper has no metadata, so nothing cascades into it.
		if violations := validate(t, value); violations.Has() {
			t.Errorf("unexpected violations:\n%s", violations)
		}
		err := validateError(t, map[string][]*badMetadata{"k": {{arg: &other.Name}, {arg: &local}}})
		if !strings.Contains(err.Error(), `at "[k][0]"`) {
			t.Errorf("error = %q, want it to mention the path [k][0]", err)
		}
	})

	t.Run("metadata outside of a validator", func(t *testing.T) {
		s := &signUp{}
		m := &validator.Metadata{}
		// Must not panic.
		s.Constraints(m)
		m.Class(validator.NotNull{})
	})
}

type node struct {
	Name     string           `json:"name"`
	Parent   *node            `json:"parent"`
	Children []*node          `json:"children"`
	Index    map[string]*node `json:"index"`
}

func (n *node) Constraints(m *validator.Metadata) {
	m.Property(&n.Name, validator.NotBlank{})
	m.Property(&n.Parent, validator.Valid{})
	m.Property(&n.Children, validator.Valid{})
	m.Property(&n.Index, validator.Valid{})
}

type selfContaining struct {
	Kids map[string]selfContaining `json:"kids"`
}

func (s *selfContaining) Constraints(m *validator.Metadata) {
	m.Property(&s.Kids, validator.Valid{})
}

func TestReferenceCycles(t *testing.T) {
	t.Run("parent and children", func(t *testing.T) {
		root := &node{Name: "root"}
		child := &node{Parent: root}
		root.Children = []*node{child, child}
		root.Index = map[string]*node{"self": root, "child": child}
		root.Parent = root

		got := paths(validate(t, root))
		// The shared child is validated at every path that reaches it, and
		// the cycles back to the root stop there.
		want := []string{"children[0].name", "children[1].name", "index[child].name"}
		if !slices.Equal(got, want) {
			t.Errorf("paths = %q, want %q", got, want)
		}
	})
	t.Run("slice that contains itself", func(t *testing.T) {
		s := make([]any, 1)
		s[0] = s
		validateError(t, s)
	})
	t.Run("map of values that contains itself", func(t *testing.T) {
		kids := map[string]selfContaining{}
		kids["me"] = selfContaining{Kids: kids}
		validateError(t, selfContaining{Kids: kids})
	})
	t.Run("pointer to itself", func(t *testing.T) {
		var p any
		p = &p
		if violations := validate(t, p, validator.NotNull{}, validator.Length{Min: 1}, validator.Valid{}); len(violations) != 1 {
			t.Errorf("got %d violations, want the NotNull one:\n%s", len(violations), violations)
		}
	})
}

func TestContextAccessors(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "request")
	root := &signUp{Address: address{City: "Paris"}, Items: []item{{Name: "book"}}}

	type seen struct {
		path   string
		object any
		value  any
	}
	var calls []seen
	spy := validator.Callback{Func: func(c *validator.Context) {
		if c.Context().Value(key{}) != "request" {
			t.Error("Context() is not the context given to Validate")
		}
		if c.Root() != any(root) {
			t.Errorf("Root() = %v, want the validated value", c.Root())
		}
		calls = append(calls, seen{c.PropertyPath(), c.Object(), c.Value()})
	}}

	violations, err := validator.New().Validate(ctx, root, validator.All{Constraints: []validator.Constraint{spy}}, spy)
	if err == nil {
		t.Fatalf("All on a struct should fail, got violations:\n%s", violations)
	}

	calls = nil
	nested := []validator.Constraint{spy}
	_, err = validator.New().Validate(ctx, root, spy, validator.Callback{Func: func(c *validator.Context) {
		c.Validate(root.Address.City, "address.city", nested...)
		c.Validate(root.Items, "items", validator.All{Constraints: nested})
		c.Validate(root.Items[0], "[0]", nested...)
		c.Validate("same", "", nested...)
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []seen{
		{"", nil, root},
		{"address.city", nil, "Paris"},
		{"items[0]", nil, root.Items[0]},
		{"[0]", nil, root.Items[0]},
		{"", nil, "same"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %+v\nwant    %+v", calls, want)
	}
}

type order struct {
	Lines []orderLine `json:"lines"`
	Total int         `json:"total"`
}

type orderLine struct {
	Quantity int `json:"quantity"`
	seenAs   *orderLine
	seenPath string
}

func (o *order) Constraints(m *validator.Metadata) {
	m.Property(&o.Lines, validator.Valid{})
	m.Class(validator.Callback{Func: func(ctx *validator.Context) {
		if ctx.Object() != any(o) || ctx.Value() != any(o) {
			ctx.AddViolation("Object() and Value() should be the validated struct.")
		}
		sum := 0
		for i, line := range o.Lines {
			sum += line.Quantity
			if line.Quantity == 0 {
				ctx.BuildViolation("Empty line.").AtPath(fmt.Sprintf("lines[%d].quantity", i)).SetInvalidValue(line.Quantity).Add()
			}
		}
		if sum != o.Total {
			ctx.BuildViolation("The total should be {{ sum }}.").SetParameter("{{ sum }}", fmt.Sprint(sum)).AtPath("total").Add()
		}
	}})
}

func (l *orderLine) Constraints(m *validator.Metadata) {
	m.Class(validator.Callback{Func: func(ctx *validator.Context) {
		l.seenAs, _ = ctx.Object().(*orderLine)
		l.seenPath = ctx.PropertyPath()
	}})
}

func TestObjectIsTheStructBeingValidated(t *testing.T) {
	o := &order{Lines: []orderLine{{Quantity: 2}, {Quantity: 0}}, Total: 3}
	violations := validate(t, o)

	want := []string{"lines[1].quantity: Empty line.", "total: The total should be 2."}
	var got []string
	for _, v := range violations {
		got = append(got, v.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("violations = %q, want %q", got, want)
	}
	if violations[0].InvalidValue != 0 {
		t.Errorf("InvalidValue = %v, want the quantity", violations[0].InvalidValue)
	}
	// Elements of a slice are validated in place, not as copies.
	for i := range o.Lines {
		line := &o.Lines[i]
		if line.seenAs != line || line.seenPath != fmt.Sprintf("lines[%d]", i) {
			t.Errorf("line %d was validated as %p at %q, want %p", i, line.seenAs, line.seenPath, line)
		}
	}
}

func TestDeclarationOrder(t *testing.T) {
	var calls []string
	record := func(name string) validator.Constraint {
		return validator.Callback{Func: func(*validator.Context) { calls = append(calls, name) }}
	}
	value := &ordered{record: record}
	validate(t, value)
	if want := []string{"class-1", "b", "a", "class-2", "a-again"}; !slices.Equal(calls, want) {
		t.Errorf("order = %q, want %q", calls, want)
	}
}

type ordered struct {
	A, B   string
	record func(string) validator.Constraint
}

func (o *ordered) Constraints(m *validator.Metadata) {
	m.Class(o.record("class-1")).
		Property(&o.B, o.record("b")).
		Property(&o.A, o.record("a")).
		Class(o.record("class-2")).
		Property(&o.A, o.record("a-again"))
}

func TestWithPropertyNamer(t *testing.T) {
	v := validator.New(validator.WithPropertyNamer(func(f reflect.StructField) string {
		if f.Anonymous {
			return ""
		}
		return strings.ToUpper(f.Name)
	}))
	violations, err := v.Validate(context.Background(), &extended{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := paths(violations), []string{"ID", "ROLE", "ID"}; !slices.Equal(got, want) {
		t.Errorf("paths = %q, want %q", got, want)
	}

	violations, err = v.Validate(context.Background(), &signUp{Address: address{Zip: ptr("1")}, Password: "x", Email: "x"})
	if err != nil {
		t.Fatal(err)
	}
	// The last one is the literal sub-path given to AtPath by the callback.
	want := []string{"EMAIL", "PASSWORD", "ADDRESS.CITY", "ADDRESS.ZIP", "password"}
	if got := paths(violations); !slices.Equal(got, want) {
		t.Errorf("paths = %q, want %q", got, want)
	}
}

func TestWithTranslator(t *testing.T) {
	catalog := map[string]string{
		"This value should not be blank.": "Cette valeur ne doit pas être vide.",
		"This value is too short. It should have {{ limit }} character or more.|This value is too short. It should have {{ limit }} characters or more.": "Cette chaîne est trop courte. Elle doit avoir au minimum {{ limit }} caractère.|Cette chaîne est trop courte. Elle doit avoir au minimum {{ limit }} caractères.",
		"This value should satisfy at least one of the following constraints:":                                                                           "Cette valeur doit satisfaire à au moins une des contraintes suivantes :",
	}
	type call struct {
		message string
		count   string
	}
	var calls []call
	v := validator.New(validator.WithTranslator(func(message string, params map[string]string) string {
		calls = append(calls, call{message, params["%count%"]})
		if translated, ok := catalog[message]; ok {
			return translated
		}
		return message
	}))

	tests := []struct {
		name       string
		value      any
		constraint validator.Constraint
		want       string
	}{
		{"simple", "", validator.NotBlank{}, "Cette valeur ne doit pas être vide."},
		{"plural", "abc", validator.Length{Min: 5}, "Cette chaîne est trop courte. Elle doit avoir au minimum 5 caractères."},
		{"singular", " ", validator.Length{Min: 1, CountUnit: validator.CountBytes, Max: 1}, "This value should have exactly 1 character."},
		{"untranslated", "x", validator.Email{}, "This value is not a valid email address."},
		{
			"composite", "ab",
			validator.AtLeastOneOf{Constraints: []validator.Constraint{validator.Blank{}, validator.Length{Min: 5}}},
			"Cette valeur doit satisfaire à au moins une des contraintes suivantes : [1] This value should be blank. [2] Cette chaîne est trop courte. Elle doit avoir au minimum 5 caractères.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			violations, err := v.Validate(context.Background(), tt.value, tt.constraint)
			if err != nil {
				t.Fatal(err)
			}
			if len(violations) != 1 || violations[0].Message != tt.want {
				t.Errorf("violations = %q, want the message %q", violations, tt.want)
			}
		})
	}

	t.Run("receives the template and the count", func(t *testing.T) {
		calls = nil
		violations, err := v.Validate(context.Background(), "abc", validator.Length{Min: 5})
		if err != nil {
			t.Fatal(err)
		}
		template := "This value is too short. It should have {{ limit }} character or more.|This value is too short. It should have {{ limit }} characters or more."
		if want := []call{{template, "5"}}; !slices.Equal(calls, want) {
			t.Errorf("calls = %+v, want %+v", calls, want)
		}
		if violations[0].MessageTemplate != template {
			t.Errorf("MessageTemplate = %q, want the untranslated template", violations[0].MessageTemplate)
		}
		if _, leaked := violations[0].Parameters["%count%"]; leaked {
			t.Error("the count given to the translator leaked into the parameters of the violation")
		}
	})

	t.Run("a translator may render the message itself", func(t *testing.T) {
		rendering := validator.New(validator.WithTranslator(func(_ string, params map[string]string) string {
			return "au moins " + params["{{ limit }}"] + " (" + params["%count%"] + ")"
		}))
		violations, err := rendering.Validate(context.Background(), "abc", validator.Length{Min: 5})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := violations[0].Message, "au moins 5 (5)"; got != want {
			t.Errorf("message = %q, want %q", got, want)
		}
	})
}

func TestContextCancellation(t *testing.T) {
	t.Run("already cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		violations, err := validator.New().Validate(ctx, "", validator.NotBlank{})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
		if violations != nil {
			t.Errorf("violations = %v, want nil", violations)
		}
	})
	t.Run("already cancelled, struct", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := validator.New().Validate(ctx, &signUp{}); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})
	t.Run("cancelled while validating", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ran := 0
		stop := validator.Callback{Func: func(c *validator.Context) {
			ran++
			c.AddViolation("Reported before the cancellation.")
			cancel()
		}}
		values := make([]int, 100)
		violations, err := validator.New().Validate(ctx, values, validator.All{Constraints: []validator.Constraint{stop}})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
		if violations != nil {
			t.Errorf("violations = %v, want nil", violations)
		}
		if ran != 1 {
			t.Errorf("the constraint ran %d times, want 1", ran)
		}
	})
	t.Run("nil context and zero validator", func(t *testing.T) {
		var v validator.Validator
		var nilCtx context.Context
		violations, err := v.Validate(nilCtx, "", validator.NotBlank{})
		if err != nil || len(violations) != 1 {
			t.Errorf("Validate = %v, %v, want one violation", violations, err)
		}
		var nilValidator *validator.Validator
		violations, err = nilValidator.Validate(context.Background(), &signUp{})
		if err != nil || len(violations) != 4 {
			t.Errorf("Validate = %v, %v, want four violations", violations, err)
		}
	})
}

func TestConcurrentUse(t *testing.T) {
	v := validator.New(validator.WithTranslator(func(message string, _ map[string]string) string { return message }))
	shared := validSignUp()
	shared.Tags = []string{"a"}
	constraints := []validator.Constraint{validator.NotBlank{}, validator.Length{Min: 3}, validator.Email{}}

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				// The same instance is read by every goroutine.
				violations, err := v.Validate(context.Background(), &shared)
				if err != nil || len(violations) != 1 || violations[0].PropertyPath != "tags[0]" {
					t.Errorf("goroutine %d: Validate = %v, %v", i, violations, err)
					return
				}
				violations, err = v.Validate(context.Background(), "ab", constraints...)
				if err != nil || len(violations) != 2 {
					t.Errorf("goroutine %d: Validate = %v, %v", i, violations, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
