package validator

import "github.com/joaoprofile/gofi-sdk-go/base/internal/structcheck"

// IsStruct returns an error unless s is a struct.
func IsStruct(s any) error { return structcheck.IsStruct(s) }

// IsStructP returns an error unless s is a pointer to a struct.
func IsStructP(s any) error { return structcheck.IsStructP(s) }
