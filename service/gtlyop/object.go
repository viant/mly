package gtlyop

import (
	"log"
	"reflect"

	"github.com/viant/gtly"
	"github.com/viant/mly/service/config"
)

var int64Type = reflect.TypeOf(int64(0))

// safeFieldType widens integer kinds omitted by xunsafe.(*Field).Set to int64
// so gtly.(*Object).SetValue cannot fall through to its unsafe.Pointer store.
// Keep in sync with shared/transfer.widenForGtly.
func safeFieldType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Int8, reflect.Int16, reflect.Int32,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return int64Type
	default:
		return t
	}
}

func NewObjectProvider(config *config.Model) (*gtly.Provider, error) {
	verbose := config.Debug
	inputs := config.Inputs

	var fields = make([]*gtly.Field, len(inputs))
	for i, field := range inputs {
		fieldType := safeFieldType(field.RawType())
		if verbose {
			log.Printf("[%s NewObjectProvider] %s %v", config.ID, field.Name, fieldType)
		}

		fields[i] = &gtly.Field{
			Name: field.Name,
			Type: fieldType,
		}
	}
	provider, err := gtly.NewProvider("input", fields...)
	if err != nil {
		return nil, err
	}
	return provider, nil
}
