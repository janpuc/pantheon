package workflow

import (
	"reflect"
	"testing"
)

func TestMapKeysDeterministicOrder(t *testing.T) {
	in := map[string]string{
		"z.go":      "",
		"main.go":   "",
		"go.mod":    "",
		"a_test.go": "",
	}
	want := []string{"a_test.go", "go.mod", "main.go", "z.go"}
	for i := 0; i < 20; i++ {
		got := mapKeys(in)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("iteration %d: got %v, want %v", i, got, want)
		}
	}
}
