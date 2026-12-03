package nilcheck_test

import (
	"testing"
	"unsafe"

	"github.com/rynvaro/axiom/internal/nilcheck"
)

type nilableStruct struct {
	p *int
}

func TestIsNil(t *testing.T) {
	var (
		nilPtr      *int
		nilMap      map[string]int
		nilSlice    []int
		nilChan     chan int
		nilFunc     func()
		nilUnsafe   unsafe.Pointer
		nilIface    any
		nonNilInt   = 0
		nonNilPtr   = &nonNilInt
		nonNilMap   = map[string]int{}
		nonNilSlice = []int{}
		nonNilChan  = make(chan int)
		nonNilFunc  = func() {}
	)
	cases := []struct {
		name string
		v    any
		want bool
	}{
		{"nil interface", nil, true},
		{"nil interface value", nilIface, true},
		{"typed-nil pointer", nilPtr, true},
		{"typed-nil map", nilMap, true},
		{"typed-nil slice", nilSlice, true},
		{"typed-nil channel", nilChan, true},
		{"typed-nil func", nilFunc, true},
		{"typed-nil unsafe pointer", nilUnsafe, true},
		{"typed-nil pointer in interface", any(nilPtr), true},
		{"typed-nil struct pointer", (*nilableStruct)(nil), true},
		{"non-nil pointer", nonNilPtr, false},
		{"non-nil map", nonNilMap, false},
		{"non-nil slice", nonNilSlice, false},
		{"non-nil channel", nonNilChan, false},
		{"non-nil func", nonNilFunc, false},
		{"zero int", 0, false},
		{"empty string", "", false},
		{"false bool", false, false},
		{"zero struct", nilableStruct{}, false},
		{"struct with nil field", nilableStruct{p: nil}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := nilcheck.IsNil(c.v); got != c.want {
				t.Errorf("IsNil(%T) = %v, want %v", c.v, got, c.want)
			}
		})
	}
}
