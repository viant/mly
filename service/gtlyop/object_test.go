package gtlyop

import (
	"math"
	"reflect"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/viant/mly/service/config"
	"github.com/viant/mly/shared"
	"github.com/viant/mly/shared/transfer"
)

func TestNewObjectProvider_Int32NoHeapCorruption(t *testing.T) {
	cfg := &config.Model{
		ID: "int32_regression",
		MetaInput: shared.MetaInput{
			Inputs: []*shared.Field{
				{Name: "a", DataType: "int32"},
				{Name: "b", DataType: "int32"},
				{Name: "c", DataType: "int32"},
				{Name: "label", DataType: "string"},
			},
		},
	}
	cfg.MetaInput.Init()

	provider, err := NewObjectProvider(cfg)
	require.NoError(t, err)

	input := &transfer.Input{BatchSize: 2}
	input.Init(4)

	aVal, err := input.SetAt(0, "a", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, aVal.Set(int32(24970283), int32(math.MinInt32)))

	bVal, err := input.SetAt(1, "b", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, bVal.Set(int32(101), int32(math.MaxInt32)))

	cVal, err := input.SetAt(2, "c", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, cVal.Set(int32(-42), int32(0)))

	lblVal, err := input.SetAt(3, "label", reflect.String)
	require.NoError(t, err)
	require.NoError(t, lblVal.Set("first", "second"))

	// Reverse the set order for field "a" vs "b" in a second input to detect
	// 8-byte over-writes clobbering an adjacent 4-byte int32 slot.
	revInput := &transfer.Input{BatchSize: 1}
	revInput.Init(3)
	rb, err := revInput.SetAt(0, "b", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, rb.Set(int32(777)))
	ra, err := revInput.SetAt(1, "a", reflect.Int32)
	require.NoError(t, err)
	require.NoError(t, ra.Set(int32(24970283)))
	rl, err := revInput.SetAt(2, "label", reflect.String)
	require.NoError(t, err)
	require.NoError(t, rl.Set("intact"))

	obj0 := input.ObjectAt(provider, 0)
	assert.Equal(t, int64(24970283), obj0.Value("a"))
	assert.Equal(t, int64(101), obj0.Value("b"))
	assert.Equal(t, int64(-42), obj0.Value("c"))
	assert.Equal(t, "first", obj0.Value("label"))
	assert.Equal(t, int64(24970283), obj0.Proto().Accessor("a").Int64(obj0))

	obj1 := input.ObjectAt(provider, 1)
	assert.Equal(t, int64(math.MinInt32), obj1.Value("a"))
	assert.Equal(t, int64(math.MaxInt32), obj1.Value("b"))
	assert.Equal(t, int64(0), obj1.Value("c"))
	assert.Equal(t, "second", obj1.Value("label"))

	revObj := revInput.ObjectAt(provider, 0)
	assert.Equal(t, int64(24970283), revObj.Value("a"))
	assert.Equal(t, int64(777), revObj.Value("b"))
	assert.Equal(t, "intact", revObj.Value("label"))

	// Stress GC write barriers while constructing objects with int32 fields.
	for i := 0; i < 2000; i++ {
		o := input.ObjectAt(provider, i%2)
		if i%200 == 0 {
			runtime.GC()
		}
		_ = o.Value("a")
	}
	runtime.GC()
}

func TestNewObjectProvider_AllScalarTypes(t *testing.T) {
	cfg := &config.Model{
		ID: "all_scalars",
		MetaInput: shared.MetaInput{
			Inputs: []*shared.Field{
				{Name: "s", DataType: "string"},
				{Name: "flag", DataType: "bool"},
				{Name: "i", DataType: "int"},
				{Name: "i32", DataType: "int32"},
				{Name: "i64", DataType: "int64"},
				{Name: "f32", DataType: "float32"},
				{Name: "f64", DataType: "float64"},
			},
		},
	}
	cfg.MetaInput.Init()

	provider, err := NewObjectProvider(cfg)
	require.NoError(t, err)

	input := &transfer.Input{BatchSize: 1}
	input.Init(7)

	set := func(idx int, name string, kind reflect.Kind, val interface{}) {
		t.Helper()
		v, err := input.SetAt(idx, name, kind)
		require.NoError(t, err)
		require.NoError(t, v.Set(val))
	}
	set(0, "s", reflect.String, "hello")
	set(1, "flag", reflect.Bool, true)
	set(2, "i", reflect.Int, 123)
	set(3, "i32", reflect.Int32, int32(456))
	set(4, "i64", reflect.Int64, int64(789))
	set(5, "f32", reflect.Float32, float32(1.5))
	set(6, "f64", reflect.Float64, float64(2.25))

	obj := input.ObjectAt(provider, 0)
	assert.Equal(t, "hello", obj.Value("s"))
	assert.Equal(t, true, obj.Value("flag"))
	assert.Equal(t, 123, obj.Value("i"))
	assert.Equal(t, int64(456), obj.Value("i32"))
	assert.Equal(t, int64(789), obj.Value("i64"))
	assert.Equal(t, float32(1.5), obj.Value("f32"))
	assert.Equal(t, float64(2.25), obj.Value("f64"))
}

func TestSafeFieldType(t *testing.T) {
	widened := []reflect.Type{
		reflect.TypeOf(int8(0)),
		reflect.TypeOf(int16(0)),
		reflect.TypeOf(int32(0)),
		reflect.TypeOf(uint(0)),
		reflect.TypeOf(uint8(0)),
		reflect.TypeOf(uint16(0)),
		reflect.TypeOf(uint32(0)),
		reflect.TypeOf(uint64(0)),
		reflect.TypeOf(uintptr(0)),
	}
	for _, typ := range widened {
		assert.Equal(t, int64Type, safeFieldType(typ), "kind %s should widen to int64", typ.Kind())
	}

	unchanged := []reflect.Type{
		nil,
		reflect.TypeOf(""),
		reflect.TypeOf(false),
		reflect.TypeOf(int(0)),
		reflect.TypeOf(int64(0)),
		reflect.TypeOf(float32(0)),
		reflect.TypeOf(float64(0)),
	}
	for _, typ := range unchanged {
		assert.Equal(t, typ, safeFieldType(typ))
	}
}
