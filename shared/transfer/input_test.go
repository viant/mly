package transfer

import (
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/viant/gtly"
)

func TestWidenForGtly(t *testing.T) {
	cases := []struct {
		name string
		in   interface{}
		want interface{}
	}{
		{name: "int32", in: int32(24970283), want: int64(24970283)},
		{name: "int32_min", in: int32(math.MinInt32), want: int64(math.MinInt32)},
		{name: "int16", in: int16(-12), want: int64(-12)},
		{name: "int8", in: int8(-3), want: int64(-3)},
		{name: "uint", in: uint(42), want: int64(42)},
		{name: "uint64", in: uint64(99), want: int64(99)},
		{name: "uint32", in: uint32(7), want: int64(7)},
		{name: "uint16", in: uint16(8), want: int64(8)},
		{name: "uint8", in: uint8(9), want: int64(9)},
		{name: "uintptr", in: uintptr(10), want: int64(10)},
		{name: "int_unchanged", in: int(5), want: int(5)},
		{name: "int64_unchanged", in: int64(6), want: int64(6)},
		{name: "float32_unchanged", in: float32(1.5), want: float32(1.5)},
		{name: "float64_unchanged", in: float64(2.5), want: float64(2.5)},
		{name: "string_unchanged", in: "abc", want: "abc"},
		{name: "bool_unchanged", in: true, want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, widenForGtly(tc.in))
		})
	}
}

func TestInput_ObjectAt_WidensInt32(t *testing.T) {
	provider, err := gtly.NewProvider("input",
		&gtly.Field{Name: "id", Type: reflect.TypeOf(int64(0))},
		&gtly.Field{Name: "name", Type: reflect.TypeOf("")},
	)
	require.NoError(t, err)

	input := &Input{BatchSize: 2}
	input.Init(2)
	idVal, err := input.SetAt(0, "id", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, idVal.Set(int32(100), int32(-200)))
	nameVal, err := input.SetAt(1, "name", reflect.String)
	require.NoError(t, err)
	require.NoError(t, nameVal.Set("a", "b"))

	obj0 := input.ObjectAt(provider, 0)
	assert.Equal(t, int64(100), obj0.Value("id"))
	assert.Equal(t, "a", obj0.Value("name"))

	obj1 := input.ObjectAt(provider, 1)
	assert.Equal(t, int64(-200), obj1.Value("id"))
	assert.Equal(t, "b", obj1.Value("name"))
}
