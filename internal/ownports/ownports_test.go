// SPDX-License-Identifier: Apache-2.0

package ownports

import (
	"reflect"
	"testing"
)

func TestRegisterUnregisterAndSubscribe(t *testing.T) {
	var seen [][]int
	stop := Subscribe(func(p []int) { seen = append(seen, p) })
	defer stop()

	un1 := Register(41001)
	un2 := Register(41002)
	unDup := Register(41001) // refcounted: two owners of one port
	if got := Ports(); !reflect.DeepEqual(got, []int{41001, 41002}) {
		t.Fatalf("Ports() = %v", got)
	}
	un1()
	if !Has(41001) {
		t.Fatal("port dropped while a second owner still holds it")
	}
	unDup()
	un2()
	if Has(41001) || Has(41002) || len(Ports()) != 0 {
		t.Fatalf("ports left after every owner unregistered: %v", Ports())
	}
	un1() // a second call is a no-op, never a negative count
	if Has(41001) {
		t.Fatal("double unregister re-added a port")
	}
	if len(seen) < 3 {
		t.Fatalf("subscriber not told of changes: %v", seen)
	}
	if Register(0); Has(0) {
		t.Fatal("port 0 must be ignored")
	}
}
