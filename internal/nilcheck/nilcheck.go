// Package nilcheck provides a single shared typed-nil predicate for
// the module. It is a standard-library-only leaf: it imports nothing
// from the module, so the root package, the private execution engine
// and the tool registry can all use it without creating a dependency
// cycle or widening any public API.
//
// The predicate exists because a plain == nil check catches only a
// nil interface. A typed-nil value (a nil pointer stored in an
// interface) would pass it and fail only later, at the first call —
// after a Run was admitted, or after a binding was installed. Each
// caller keeps its own error and policy decisions; this helper
// returns only a boolean.
package nilcheck

import "reflect"

// IsNil reports whether v is nil, including a typed-nil value: a
// nil-capable dynamic kind (channel, function, interface, map,
// pointer, slice or unsafe pointer) whose value is nil. Ordinary
// non-nilable values are never nil.
func IsNil(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map,
		reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return value.IsNil()
	default:
		return false
	}
}
