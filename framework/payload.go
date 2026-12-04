package framework

import (
	"fmt"
	"mime"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/httpkernel"
)

// decodeForm fills the struct pointed to by target from a submitted form.
// A field is filled from the key named by its `form` tag, else its `json`
// tag, else its name. Supported field types: strings, booleans, integers,
// floats, slices of those, and pointers to those.
func decodeForm(r *httpfoundation.Request, target any) error {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/x-www-form-urlencoded" && mediaType != "multipart/form-data" {
		return httpkernel.UnsupportedMediaType(fmt.Sprintf("Unsupported format, expects \"json\" or a form, but %q given.", mediaType))
	}
	v := reflect.ValueOf(target)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("MapRequestPayload expects a pointer to a struct, got %T", target)
	}
	return fillStruct(v.Elem(), r.Post.All())
}

func fieldKey(f reflect.StructField) (string, bool) {
	for _, tag := range []string{"form", "json"} {
		if raw, ok := f.Tag.Lookup(tag); ok {
			name, _, _ := strings.Cut(raw, ",")
			if name == "-" {
				return "", false
			}
			if name != "" {
				return name, true
			}
		}
	}
	return f.Name, true
}

func fillStruct(v reflect.Value, values url.Values) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			if err := fillStruct(v.Field(i), values); err != nil {
				return err
			}
			continue
		}
		key, ok := fieldKey(field)
		if !ok {
			continue
		}
		raw, present := values[key]
		if !present {
			raw, present = values[key+"[]"]
		}
		if !present || len(raw) == 0 {
			continue
		}
		if err := setField(v.Field(i), raw); err != nil {
			return httpkernel.BadRequest(fmt.Sprintf("The value of %q is invalid: %v.", key, err))
		}
	}
	return nil
}

func setField(f reflect.Value, raw []string) error {
	switch f.Kind() {
	case reflect.Pointer:
		elem := reflect.New(f.Type().Elem())
		if err := setField(elem.Elem(), raw); err != nil {
			return err
		}
		f.Set(elem)
		return nil
	case reflect.Slice:
		if f.Type().Elem().Kind() == reflect.Uint8 {
			f.SetBytes([]byte(raw[0]))
			return nil
		}
		slice := reflect.MakeSlice(f.Type(), len(raw), len(raw))
		for i, item := range raw {
			if err := setField(slice.Index(i), []string{item}); err != nil {
				return err
			}
		}
		f.Set(slice)
		return nil
	}
	value := raw[0]
	switch f.Kind() {
	case reflect.String:
		f.SetString(value)
	case reflect.Bool:
		switch strings.ToLower(value) {
		case "1", "true", "on", "yes":
			f.SetBool(true)
		case "", "0", "false", "off", "no":
			f.SetBool(false)
		default:
			return fmt.Errorf("%q is not a boolean", value)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, f.Type().Bits())
		if err != nil {
			return fmt.Errorf("%q is not an integer", value)
		}
		f.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, f.Type().Bits())
		if err != nil {
			return fmt.Errorf("%q is not a positive integer", value)
		}
		f.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(strings.TrimSpace(value), f.Type().Bits())
		if err != nil {
			return fmt.Errorf("%q is not a number", value)
		}
		f.SetFloat(n)
	default:
		return fmt.Errorf("fields of type %s cannot be filled from a form", f.Type())
	}
	return nil
}
