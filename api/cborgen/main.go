// Command cborgen writes CBOR marshalers for the record types that indigo's
// lexgen registers with lexutil.RegisterType, the same way indigo's own gen
// command does for its api packages. api/generate.sh runs it after lexgen and
// writes records.go, the list of record types per package.
package main

import (
	"fmt"
	"os"
	"reflect"

	cbg "github.com/whyrusleeping/cbor-gen"
)

type recordPackage struct {
	file, pkg string
	records   []any
}

func main() {
	gen := cbg.Gen{MaxStringLength: 1_000_000}
	for _, p := range records {
		types := withNested(p.records)
		if err := gen.WriteMapEncodersToFile(p.file, p.pkg, types...); err != nil {
			fmt.Fprintf(os.Stderr, "cborgen %s: %v\n", p.file, err)
			os.Exit(1)
		}
	}
}

// withNested adds every struct type declared in the records' package that a
// record reaches through its fields, so nested objects and unions get
// marshalers too.
func withNested(records []any) []any {
	seen := map[reflect.Type]bool{}
	var out []any
	var walk func(t reflect.Type, pkg string)
	walk = func(t reflect.Type, pkg string) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || t.PkgPath() != pkg || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, reflect.New(t).Elem().Interface())
		for i := range t.NumField() {
			walk(t.Field(i).Type, pkg)
		}
	}
	for _, r := range records {
		t := reflect.TypeOf(r)
		walk(t, t.PkgPath())
	}
	return out
}
