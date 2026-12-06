package distro

import (
	"reflect"
	"sort"
	"testing"
)

// compile-time: both families satisfy the shared contract
var (
	_ Distro = (*debian)(nil)
	_ Distro = (*rhel)(nil)
)

// exported returns method name -> signature (receiver dropped).
func exported(t reflect.Type, skipRecv bool) map[string]string {
	out := map[string]string{}
	for i := 0; i < t.NumMethod(); i++ {
		m := t.Method(i)
		ft := m.Type
		s := "func("
		for j := 0; j < ft.NumIn(); j++ {
			if skipRecv && j == 0 {
				continue
			}
			s += ft.In(j).String() + ","
		}
		s += ")("
		for j := 0; j < ft.NumOut(); j++ {
			s += ft.Out(j).String() + ","
		}
		out[m.Name] = s + ")"
	}
	return out
}

func names(m map[string]string) []string {
	var n []string
	for k := range m {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// mirrors the bash "same contract" test: identical exported method sets.
func TestSameContract(t *testing.T) {
	want := exported(reflect.TypeOf((*Distro)(nil)).Elem(), false)
	for name, typ := range map[string]reflect.Type{"debian": reflect.TypeOf(&debian{}), "rhel": reflect.TypeOf(&rhel{})} {
		got := exported(typ, true)
		if !reflect.DeepEqual(names(got), names(want)) {
			t.Errorf("%s methods:\n got %v\nwant %v", name, names(got), names(want))
		}
		for k, sig := range want {
			if got[k] != sig {
				t.Errorf("%s.%s: got %s want %s", name, k, got[k], sig)
			}
		}
	}
	if len(want) < 30 {
		t.Fatalf("suspiciously small contract: %d", len(want))
	}
}
