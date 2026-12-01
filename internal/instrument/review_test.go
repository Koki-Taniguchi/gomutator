package instrument

import (
	"fmt"
	"testing"
)

// TestUnionOfConstraints: a union's term can be a constraint of its own
// (Floats | ~int): its types count, so a float in it keeps the type
// parameter's sites from being weak (-0.0 == 0.0).
func TestUnionOfConstraints(t *testing.T) {
	res := instrumentSrc(t, `package p

type Floats interface{ ~float64 }

type Ints interface{ ~int }

type N interface {
	Floats | ~int
	~float64 | ~int
}

type I interface {
	Ints | ~int8
	~int | ~int8
}

func Neg[T N](a T) T { return -a }

func NegI[T I](a T) T { return -a }
`, nil)
	weak := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator == "UnaryOperator" {
			weak[m.Func] = m.Weak
		}
	}
	if fmt.Sprint(weak) != "map[Neg:false NegI:true]" {
		t.Errorf("weak %v", weak)
	}
}
