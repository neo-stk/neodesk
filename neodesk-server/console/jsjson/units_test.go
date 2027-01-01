package jsjson

import (
	"reflect"
	"testing"
)

func TestKeys(t *testing.T) {
	v, err := Parse(`{"b":1,"2":2,"a":3,"1":4,"b":5}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Keys(); !reflect.DeepEqual(got, []string{"1", "2", "b", "a"}) {
		t.Errorf("Keys = %q", got)
	}
	keys := v.Keys()
	keys[0] = "changed"
	if v.Keys()[0] != "1" {
		t.Errorf("the keys a caller changed changed the object")
	}
	for _, text := range []string{`[1,2]`, `"ab"`, `5`, `null`, `true`} {
		v, _ := Parse(text)
		if got := v.Keys(); got != nil {
			t.Errorf("Keys of %s = %q, want none", text, got)
		}
	}
}
