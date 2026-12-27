package plugin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	rt "github.com/arnodel/golua/runtime"
)

// maxDepth stops a table that holds itself.
const maxDepth = 32

func str(text string) rt.Value { return rt.StringValue(text) }

// toLua turns decoded JSON into Lua values. A null becomes nil, so a field
// holding one reads as absent.
func (r *run) toLua(value any) rt.Value {
	r.lua.RequireBytes(64)
	switch value := value.(type) {
	case bool:
		return rt.BoolValue(value)
	case json.Number:
		if whole, err := value.Int64(); err == nil {
			return rt.IntValue(whole)
		}
		fraction, _ := value.Float64()
		return rt.FloatValue(fraction)
	case string:
		r.lua.RequireBytes(len(value))
		return str(value)
	case []any:
		table := rt.NewTableWithCapacity(len(value), 0)
		for i, item := range value {
			table.Set(rt.IntValue(int64(i+1)), r.toLua(item))
		}
		return rt.TableValue(table)
	case map[string]any:
		table := rt.NewTableWithCapacity(0, len(value))
		for key, item := range value {
			table.Set(str(key), r.toLua(item))
		}
		return rt.TableValue(table)
	}
	return rt.NilValue
}

// fromLua turns a Lua value into what encoding/json writes. An empty table is
// an object, since Lua cannot say which of the two it is.
func (r *run) fromLua(value rt.Value, depth int) (any, error) {
	r.lua.RequireCPU(10)
	table, isTable := value.TryTable()
	switch {
	case value.IsNil():
		return nil, nil
	case !isTable:
		if text, ok := value.TryString(); ok {
			return text, nil
		}
		if yes, ok := value.TryBool(); ok {
			return yes, nil
		}
		if whole, ok := value.TryInt(); ok {
			return whole, nil
		}
		if fraction, ok := value.TryFloat(); ok {
			return fraction, nil
		}
		return nil, &luaError{"cannot send a " + value.TypeName() + " out of the plugin"}
	case depth > maxDepth:
		return nil, &luaError{"a table is nested too deep"}
	}
	if count := table.Len(); count > 0 {
		list := make([]any, 0, count)
		for i := int64(1); i <= count; i++ {
			item, err := r.fromLua(table.Get(rt.IntValue(i)), depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		return list, nil
	}
	object := map[string]any{}
	return object, each(table, func(key, value rt.Value) error {
		name, ok := key.TryString()
		if !ok {
			return &luaError{"a table mixes names with other keys"}
		}
		item, err := r.fromLua(value, depth+1)
		object[name] = item
		return err
	})
}

func each(table *rt.Table, do func(key, value rt.Value) error) error {
	for key, value, ok := table.Next(rt.NilValue); ok && !key.IsNil(); key, value, ok = table.Next(key) {
		if err := do(key, value); err != nil {
			return err
		}
	}
	return nil
}

// decode fills target from a Lua value, matching a table's keys with the
// names the struct tag gives its fields. It refuses a key no field takes, so
// a misspelled one fails to load rather than do nothing.
func (r *run) decode(at string, value rt.Value, target reflect.Value, tag string) error {
	r.lua.RequireCPU(10)
	wrong := func(want string) error {
		return &luaError{fmt.Sprintf("%s: want %s, got a %s", at, want, value.TypeName())}
	}
	switch target.Kind() {
	case reflect.String:
		text, ok := value.TryString()
		if !ok {
			return wrong("a string")
		}
		target.SetString(text)
	case reflect.Bool:
		yes, ok := value.TryBool()
		if !ok {
			return wrong("true or false")
		}
		target.SetBool(yes)
	case reflect.Int64:
		whole, ok := value.TryInt()
		if !ok {
			return wrong("a whole number")
		}
		target.SetInt(whole)
	case reflect.Slice:
		table, ok := value.TryTable()
		if !ok {
			return wrong("a list")
		}
		for i := int64(1); i <= table.Len(); i++ {
			item := reflect.New(target.Type().Elem()).Elem()
			if err := r.decode(fmt.Sprintf("%s[%d]", at, i), table.Get(rt.IntValue(i)), item, tag); err != nil {
				return err
			}
			target.Set(reflect.Append(target, item))
		}
	case reflect.Struct:
		table, ok := value.TryTable()
		if !ok {
			return wrong("a table")
		}
		fields := map[string]int{}
		for i := range target.NumField() {
			if name, _, _ := strings.Cut(target.Type().Field(i).Tag.Get(tag), ","); name != "" && name != "-" {
				fields[name] = i
			}
		}
		return each(table, func(key, value rt.Value) error {
			name, _ := key.ToString()
			field, known := fields[name]
			if !known {
				return &luaError{fmt.Sprintf("%s: unknown key %q", at, name)}
			}
			return r.decode(at+"."+name, value, target.Field(field), tag)
		})
	default:
		return fmt.Errorf("%s: no way to fill a %s", at, target.Kind())
	}
	return nil
}
