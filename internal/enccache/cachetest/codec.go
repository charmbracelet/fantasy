// Package cachetest checks fantasy.EncodeCache codecs and encoders: that
// an element codec's Equal misses no field and its Clone shares no
// mutable memory, and, by differential fuzzing over changing
// conversations, that cached encoding gives exactly the uncached bytes.
// Only tests import it.
package cachetest

import (
	"reflect"
	"testing"
	"unsafe"
)

// CheckCodec checks equal and clone for T on a value with every field
// set: equal must hold for the value, its clone and a deep copy; every
// single change to the value (each field, nil versus empty, extra and
// missing elements) must make equal false in both directions; and no
// change made in place to the value may show through its clone.
func CheckCodec[T any](t *testing.T, equal func(a, b *T) bool, clone func(*T) T) {
	t.Helper()
	var x T
	fill(reflect.ValueOf(&x).Elem(), 0)
	c := clone(&x)
	if !equal(&x, &x) || !equal(&x, &c) || !equal(&c, &x) {
		t.Fatalf("%T: not equal to itself or its clone", x)
	}
	if !reflect.DeepEqual(x, c) {
		t.Fatalf("%T: clone differs:\n%+v\n%+v", x, x, c)
	}
	n := 0
	for k := 0; ; k++ {
		y := deepCopy(x)
		desc, ok := nth(reflect.ValueOf(&y).Elem(), k, false)
		if !ok {
			break
		}
		if reflect.DeepEqual(x, y) {
			continue // e.g. setting a field to what it held
		}
		n++
		if equal(&x, &y) || equal(&y, &x) {
			t.Errorf("%T: equal misses %s", x, desc)
		}
	}
	if n == 0 {
		t.Fatalf("%T: no mutations tried", x)
	}
	snap := deepCopy(c)
	for k := 0; ; k++ {
		if _, ok := nth(reflect.ValueOf(&x).Elem(), k, true); !ok {
			break
		}
	}
	if !reflect.DeepEqual(c, snap) {
		t.Errorf("%T: clone shares memory with the original:\n%+v\n%+v", x, snap, c)
	}
}

// field returns struct field i of v, settable even when unexported.
func field(v reflect.Value, i int) reflect.Value {
	f := v.Field(i)
	if !f.CanSet() {
		f = reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
	}
	return f
}

// fill sets every field reachable from v, to a depth of three pointers
// or slices so recursive types end.
func fill(v reflect.Value, depth int) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("s")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte(`{"k":1}`))
		} else if depth < 3 {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fill(v.Index(0), depth+1)
		}
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, depth+1)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, depth+1)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Pointer:
		if depth < 3 {
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), depth+1)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			fill(field(v, i), depth)
		}
	case reflect.Array:
		for i := range v.Len() {
			fill(v.Index(i), depth)
		}
	case reflect.Func, reflect.Interface, reflect.Chan:
		// none in wire types; left zero
	}
}

// deepCopy copies x through every pointer, slice and map.
func deepCopy[T any](x T) T {
	var c T
	copyValue(reflect.ValueOf(&c).Elem(), reflect.ValueOf(&x).Elem())
	return c
}

func copyValue(dst, src reflect.Value) {
	switch src.Kind() {
	case reflect.Slice:
		if src.IsNil() {
			return
		}
		s := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
		for i := range src.Len() {
			copyValue(s.Index(i), src.Index(i))
		}
		dst.Set(s)
	case reflect.Map:
		if src.IsNil() {
			return
		}
		m := reflect.MakeMapWithSize(src.Type(), src.Len())
		for it := src.MapRange(); it.Next(); {
			e := reflect.New(src.Type().Elem()).Elem()
			copyValue(e, it.Value())
			m.SetMapIndex(it.Key(), e)
		}
		dst.Set(m)
	case reflect.Pointer:
		if src.IsNil() {
			return
		}
		p := reflect.New(src.Type().Elem())
		copyValue(p.Elem(), src.Elem())
		dst.Set(p)
	case reflect.Struct:
		for i := range src.NumField() {
			copyValue(field(dst, i), field(src, i))
		}
	case reflect.Array:
		for i := range src.Len() {
			copyValue(dst.Index(i), src.Index(i))
		}
	default:
		dst.Set(src)
	}
}

// nth applies the k-th mutation reachable from v, in a fixed walk order,
// and describes it; ok is false when there are fewer than k+1. With
// inPlace it only counts and applies mutations that write into existing
// memory (values, bytes, map entries), never ones that replace a
// pointer, slice or map.
func nth(v reflect.Value, k int, inPlace bool) (desc string, ok bool) {
	w := walker{k: k, inPlace: inPlace}
	w.walk(v, v.Type().String())
	return w.desc, w.done
}

type walker struct {
	k       int // the mutation to apply; -1 counts them instead
	count   int
	inPlace bool
	done    bool
	desc    string
}

// try reports whether the current mutation is the one to apply.
func (w *walker) try(desc string, inPlace bool) bool {
	if w.done || w.inPlace && !inPlace {
		return false
	}
	if w.k < 0 {
		w.count++
		return false
	}
	if w.k > 0 {
		w.k--
		return false
	}
	w.done, w.desc = true, desc
	return true
}

func (w *walker) walk(v reflect.Value, path string) {
	if w.done {
		return
	}
	switch v.Kind() {
	case reflect.String:
		if w.try(path, true) {
			v.SetString(v.String() + "x")
		}
	case reflect.Bool:
		if w.try(path, true) {
			v.SetBool(!v.Bool())
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if w.try(path, true) {
			v.SetInt(v.Int() + 1)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if w.try(path, true) {
			v.SetUint(v.Uint() + 1)
		}
	case reflect.Float32, reflect.Float64:
		if w.try(path, true) {
			v.SetFloat(v.Float() + 1)
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			w.bytes(v, path)
			return
		}
		w.container(v, path)
		for i := range v.Len() {
			w.walk(v.Index(i), path+"[i]")
		}
	case reflect.Map:
		w.container(v, path)
		for it := v.MapRange(); it.Next() && !w.done; {
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(it.Value())
			w.walk(e, path+"[k]")
			if w.done {
				v.SetMapIndex(it.Key(), e) // in place: the map is shared, not the entry
				return
			}
		}
	case reflect.Pointer:
		if !v.IsNil() {
			if w.try(path+" = nil", false) {
				v.SetZero()
				return
			}
			w.walk(v.Elem(), path)
		} else if w.try(path+" = new", false) {
			v.Set(reflect.New(v.Type().Elem()))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			w.walk(field(v, i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Array:
		for i := range v.Len() {
			w.walk(v.Index(i), path+"[i]")
		}
	}
}

// bytes mutates a byte slice: its content in place, or its nil-ness and
// length.
func (w *walker) bytes(v reflect.Value, path string) {
	b := v.Bytes()
	switch {
	case len(b) > 0 && w.try(path+"[0]++", true):
		b[0]++
	case w.try(path+" = nil", false):
		v.SetZero()
	case w.try(path+" = empty", false):
		v.SetBytes([]byte{})
	case w.try(path+" += x", false):
		v.SetBytes(append(b[:len(b):len(b)], 'x'))
	}
}

// container mutates a slice's or map's nil-ness and size.
func (w *walker) container(v reflect.Value, path string) {
	switch v.Kind() {
	case reflect.Slice:
		switch {
		case w.try(path+" = nil", false):
			v.SetZero()
		case w.try(path+" = empty", false):
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		case w.try(path+" += zero", false):
			v.Set(reflect.Append(v, reflect.New(v.Type().Elem()).Elem()))
		}
	case reflect.Map:
		switch {
		case w.try(path+" = nil", false):
			v.SetZero()
		case w.try(path+" = empty", false):
			v.Set(reflect.MakeMap(v.Type()))
		case w.try(path+" += key", true) && !v.IsNil():
			k := reflect.New(v.Type().Key()).Elem()
			if k.Kind() == reflect.String {
				k.SetString("added")
			}
			v.SetMapIndex(k, reflect.New(v.Type().Elem()).Elem())
		}
	}
}
