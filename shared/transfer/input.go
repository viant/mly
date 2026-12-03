package transfer

import (
	"github.com/viant/gtly"
)

type Input struct {
	BatchSize int

	// cache keys
	Keys Strings

	Values

	// values that are not part of an input
	Unmapped Values
}

func (i *Input) BatchMode() bool {
	return i.BatchSize > 0
}

func (i *Input) Init(size int) {
	i.Keys = Strings{}
	i.Values = make([]Value, size)
}

func (i *Input) KeyAt(index int) string {
	if len(i.Keys.Values) <= index {
		return ""
	}

	return i.Keys.Values[index]
}

// widenForGtly widens integer types omitted by xunsafe.(*Field).Set to int64.
// Keep in sync with service/gtlyop.safeFieldType.
func widenForGtly(v interface{}) interface{} {
	switch actual := v.(type) {
	case int32:
		return int64(actual)
	case int16:
		return int64(actual)
	case int8:
		return int64(actual)
	case uint:
		return int64(actual)
	case uint64:
		return int64(actual)
	case uint32:
		return int64(actual)
	case uint16:
		return int64(actual)
	case uint8:
		return int64(actual)
	case uintptr:
		return int64(actual)
	default:
		return v
	}
}

func (i *Input) ObjectAt(provider *gtly.Provider, index int) *gtly.Object {
	result := provider.NewObject()
	for j := range i.Values {
		value := i.ValueAt(j)
		result.SetValue(value.Key(), widenForGtly(value.ValueAt(index)))
	}
	return result
}
