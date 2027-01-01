// Package structcheck holds the reflection checks shared by base/common and
// base/validator. It is a leaf: base/common is linked by every gofi service
// (through obs/logging) and must not pull in go-playground/validator.
package structcheck

import (
	"fmt"
	"reflect"
)

// IsStruct returns an error unless s is a struct.
func IsStruct(s any) error {
	if reflect.TypeOf(s).Kind() != reflect.Struct {
		return fmt.Errorf("expected a struct, got %T", s)
	}
	return nil
}

// IsStructP returns an error unless s is a pointer to a struct.
func IsStructP(s any) error {
	if reflect.TypeOf(s).Kind() != reflect.Pointer || reflect.TypeOf(s).Elem().Kind() != reflect.Struct {
		return fmt.Errorf("expected a pointer to a struct, got %T", s)
	}
	return nil
}
