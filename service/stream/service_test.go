package stream

import (
	"bytes"
	stdjson "encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/viant/afs"
	"github.com/viant/gmetric"
	"github.com/viant/mly/service/domain"
	"github.com/viant/mly/shared/common"
	"github.com/viant/tapper/config"
	"github.com/viant/tapper/msg"
	"github.com/viant/tapper/msg/json"
)

// not-batch output:single payload
type sssp struct {
	O1 string `json:"out1"`
}

type ssip struct {
	O1 int `json:"out1"`
}

type ssfp struct {
	O1 float64 `json:"out1"`
}

// batched, output:single or not-batched output:multi string payload
// mx == mixed
type mxsp struct {
	O1 []string `json:"out1"`
}

type mxip struct {
	O1 []int `json:"out1"`
}

type mxfp struct {
	O1 []float64 `json:"out1"`
}

// batched, output:multi string payload
type mmsp struct {
	O1 []struct {
		Ov []string `json:"output"`
	} `json:"out1"`
}

type mmip struct {
	O1 []struct {
		Ov []int `json:"output"`
	} `json:"out1"`
}

type mmfp struct {
	O1 []struct {
		Ov []float64 `json:"output"`
	} `json:"out1"`
}

func TestWriteObject(t *testing.T) {
	p := msg.NewProvider(2048, 32, json.New)
	os := []domain.Output{{Name: "out1"}}

	testCases := []struct {
		name    string
		batched bool
		out     []interface{}
		// expected instance
		ei func() interface{}
	}{
		{
			// batch/single - single/multi output - type
			name: "single-single-string",
			out:  []interface{}{[][]string{[]string{"a"}}},
			ei:   func() interface{} { return new(sssp) },
		},
		{
			name: "single-multi-string",
			out:  []interface{}{[][]string{[]string{"a", "b"}}},
			ei:   func() interface{} { return new(mxsp) },
		},
		{
			name:    "batch-single-string",
			batched: true,
			out:     []interface{}{[][]string{[]string{"a"}, []string{"b"}}},
			ei:      func() interface{} { return new(mxsp) },
		},
		{
			name:    "batch-multi-string",
			batched: true,
			out:     []interface{}{[][]string{[]string{"a", "b"}, []string{"c", "d"}}},
			ei:      func() interface{} { return new(mmsp) },
		},
		{
			name:    "batch-len1-multi-string",
			batched: true,
			out:     []interface{}{[][]string{[]string{"a", "b"}}},
			ei:      func() interface{} { return new(mmsp) },
		},
		{
			name: "single-single-int",
			out:  []interface{}{[][]int64{[]int64{1}}},
			ei:   func() interface{} { return new(ssip) },
		},
		{
			name: "single-multi-int",
			out:  []interface{}{[][]int64{[]int64{1, 2, 3}}},
			ei:   func() interface{} { return new(mxip) },
		},
		{
			name:    "batch-single-int",
			batched: true,
			out:     []interface{}{[][]int64{[]int64{1}, []int64{2}}},
			ei:      func() interface{} { return new(mxip) },
		},
		{
			name:    "batch-multi-int",
			batched: true,
			out:     []interface{}{[][]int64{[]int64{1, 2, 5}, []int64{3, 4, 6}}},
			ei:      func() interface{} { return new(mmip) },
		},
		{
			name:    "batch-len1-multi-int",
			batched: true,
			out:     []interface{}{[][]int64{[]int64{1, 2, 5}}},
			ei:      func() interface{} { return new(mmip) },
		},
		{
			name: "single-single-float",
			out:  []interface{}{[][]float32{[]float32{1}}},
			ei:   func() interface{} { return new(ssfp) },
		},
		{
			name: "single-multi-float",
			out:  []interface{}{[][]float32{[]float32{1, 2, 3}}},
			ei:   func() interface{} { return new(mxfp) },
		},
		{
			name:    "batch-single-float",
			batched: true,
			out:     []interface{}{[][]float32{[]float32{1}, []float32{2}}},
			ei:      func() interface{} { return new(mxfp) },
		},
		{
			name:    "batch-multi-float",
			batched: true,
			out:     []interface{}{[][]float32{[]float32{1, 2, 5}, []float32{3, 4, 6}}},
			ei:      func() interface{} { return new(mmfp) },
		},
		{
			name:    "batch-len1-multi-float",
			batched: true,
			out:     []interface{}{[][]float32{[]float32{1, 2, 5}}},
			ei:      func() interface{} { return new(mmfp) },
		},
	}

	for _, tc := range testCases {
		m := p.NewMessage()
		err := writeObject(m, tc.batched, tc.out, os)
		require.Nil(t, err, tc.name)
		b := new(bytes.Buffer)
		m.WriteTo(b)
		ei := tc.ei()
		err = stdjson.Unmarshal(b.Bytes(), ei)
		require.Nil(t, err, tc.name)
		m.Free()
	}
}

func TestScanTopLevelJSONKeys(t *testing.T) {
	testCases := []struct {
		name         string
		payload      string
		hasBatchSize bool
		hasTimestamp bool
	}{
		{
			name:         "timestamp_local prefix key with batch_size",
			payload:      `{"timestamp_local":["2026-12-09 15:53:04"],"batch_size":1}`,
			hasBatchSize: true,
			hasTimestamp: false,
		},
		{
			name:         "string value containing timestamp substring",
			payload:      `{"supply":["timestamp camera"],"batch_size":1}`,
			hasBatchSize: true,
			hasTimestamp: false,
		},
		{
			name:         "scalar string value equal to timestamp and batch_size",
			payload:      `{"field1":"timestamp","field2":"batch_size"}`,
			hasBatchSize: false,
			hasTimestamp: false,
		},
		{
			name:         "escaped quotes and colon inside string value",
			payload:      `{"note":"prefix \"timestamp\":1 \"batch_size\":2"}`,
			hasBatchSize: false,
			hasTimestamp: false,
		},
		{
			name:         "trailing escaped backslash before closing quote",
			payload:      `{"path":"dir\\","timestamp":"2026-01-02 03:04:05.000+00"}`,
			hasBatchSize: false,
			hasTimestamp: true,
		},
		{
			name:         "braces inside string value before top-level key",
			payload:      `{"url":"https://example.com/{id}/[0]","timestamp":"2026-01-02 03:04:05.000+00"}`,
			hasBatchSize: false,
			hasTimestamp: true,
		},
		{
			name:         "nested object keys ignored",
			payload:      `{"meta":{"timestamp":"2026-01-02","batch_size":2},"x":1}`,
			hasBatchSize: false,
			hasTimestamp: false,
		},
		{
			name:         "prefix key batch_size_hint ignored",
			payload:      `{"batch_size_hint":4,"x":1}`,
			hasBatchSize: false,
			hasTimestamp: false,
		},
		{
			name:         "whitespace before colon",
			payload:      "{\"timestamp\" \n\t : \"2026-01-02\", \"batch_size\" : 1}",
			hasBatchSize: true,
			hasTimestamp: true,
		},
		{
			name:         "unicode escaped top-level keys",
			payload:      `{"\u0074imestamp":"2026-01-02","\u0062atch_size":1}`,
			hasBatchSize: true,
			hasTimestamp: true,
		},
		{
			name:         "truncated string with trailing backslash",
			payload:      `{"a":"unterminated\`,
			hasBatchSize: false,
			hasTimestamp: false,
		},
	}

	for _, tc := range testCases {
		gotBatch, gotTS := scanTopLevelJSONKeys([]byte(tc.payload))
		require.Equal(t, tc.hasBatchSize, gotBatch, "%s: hasBatchSize", tc.name)
		require.Equal(t, tc.hasTimestamp, gotTS, "%s: hasTimestamp", tc.name)
	}
}

func TestServiceLogTimestampAndBatchSize(t *testing.T) {
	newTestService := func(t *testing.T) (*Service, string) {
		t.Helper()
		logPath := filepath.Join(t.TempDir(), "stream.log")
		samplePct := 100.0
		cfg := &config.Stream{
			URL:       logPath,
			SamplePct: &samplePct,
			FlushMod:  1,
		}
		svc, err := NewService(
			"test_model",
			cfg,
			afs.New(),
			func() *common.Dictionary { return nil },
			func() []domain.Output { return []domain.Output{{Name: "score"}} },
			gmetric.New(),
		)
		require.NoError(t, err)
		return svc, logPath
	}

	t.Run("emits timestamp when payload has timestamp_local", func(t *testing.T) {
		svc, logPath := newTestService(t)
		payload := []byte(`{"timestamp_local":["2026-12-09 15:53:04"],"batch_size":1}`)
		svc.Log(payload, []interface{}{[][]float32{{0.25}}}, 1500*time.Microsecond)
		require.NoError(t, svc.logger.Close())

		raw, err := os.ReadFile(logPath)
		require.NoError(t, err)
		line := strings.TrimSpace(string(raw))

		var rec struct {
			TimestampLocal []string  `json:"timestamp_local"`
			BatchSize      int       `json:"batch_size"`
			Timestamp      string    `json:"timestamp"`
			EvalDuration   int       `json:"eval_duration"`
			Score          []float64 `json:"score"`
		}
		require.NoError(t, stdjson.Unmarshal([]byte(line), &rec))
		require.Equal(t, []string{"2026-12-09 15:53:04"}, rec.TimestampLocal)
		require.Equal(t, 1, rec.BatchSize)
		require.Equal(t, 1500, rec.EvalDuration)
		require.Equal(t, []float64{0.25}, rec.Score)
		_, err = time.Parse("2006-01-02 15:04:05.000-07", rec.Timestamp)
		require.NoError(t, err, "emitted timestamp should match UTC layout: %q", rec.Timestamp)
	})

	t.Run("emits timestamp and scalar output when values contain substrings", func(t *testing.T) {
		svc, logPath := newTestService(t)
		payload := []byte(`{"supply":"timestamp camera","batch_size_hint":2}`)
		svc.Log(payload, []interface{}{[][]float32{{0.5}}}, 500*time.Microsecond)
		require.NoError(t, svc.logger.Close())

		raw, err := os.ReadFile(logPath)
		require.NoError(t, err)
		line := strings.TrimSpace(string(raw))

		var rec struct {
			Supply    string  `json:"supply"`
			Timestamp string  `json:"timestamp"`
			Score     float64 `json:"score"`
		}
		require.NoError(t, stdjson.Unmarshal([]byte(line), &rec))
		require.Equal(t, "timestamp camera", rec.Supply)
		require.NotEmpty(t, rec.Timestamp)
		require.Equal(t, 0.5, rec.Score)
	})

	t.Run("preserves existing top-level timestamp without duplicating", func(t *testing.T) {
		svc, logPath := newTestService(t)
		const existingTS = "2026-01-02 03:04:05.000+00"
		payload := []byte(`{"timestamp":"` + existingTS + `","x":1}`)
		svc.Log(payload, []interface{}{[][]float32{{0.75}}}, 250*time.Microsecond)
		require.NoError(t, svc.logger.Close())

		raw, err := os.ReadFile(logPath)
		require.NoError(t, err)
		line := strings.TrimSpace(string(raw))
		require.Equal(t, 1, strings.Count(line, `"timestamp"`), "must not emit duplicate timestamp key: %s", line)

		var rec struct {
			Timestamp string  `json:"timestamp"`
			Score     float64 `json:"score"`
		}
		require.NoError(t, stdjson.Unmarshal([]byte(line), &rec))
		require.Equal(t, existingTS, rec.Timestamp)
		require.Equal(t, 0.75, rec.Score)
	})

	t.Run("ignores malformed payloads with missing or reversed braces", func(t *testing.T) {
		svc, logPath := newTestService(t)
		svc.Log([]byte(`no braces`), []interface{}{[][]float32{{0.1}}}, time.Microsecond)
		svc.Log([]byte(`} reversed {`), []interface{}{[][]float32{{0.1}}}, time.Microsecond)
		require.NoError(t, svc.logger.Close())

		require.Equal(t, int64(2), svc.logCounterNoEnd.CountValue())
		raw, err := os.ReadFile(logPath)
		if err == nil {
			require.Empty(t, strings.TrimSpace(string(raw)))
		}
	})
}

func TestScanTopLevelJSONKeysAllocs(t *testing.T) {
	payload := []byte(`{"browser":["Safari"],"timestamp_local":["2026-12-09 15:53:04"],"supply":["timestamp camera"],"batch_size":1}`)
	allocs := testing.AllocsPerRun(100, func() {
		hasBatch, hasTS := scanTopLevelJSONKeys(payload)
		if !hasBatch || hasTS {
			t.Fatalf("unexpected result: hasBatch=%v hasTS=%v", hasBatch, hasTS)
		}
	})
	require.Zero(t, allocs, "scanTopLevelJSONKeys should not allocate on unescaped keys")
}

func BenchmarkScanTopLevelJSONKeys(b *testing.B) {
	payload := []byte(`{"browser":["Safari"],"campaign_id":[12345],"channel":["Display"],"city":["Santa Ana"],"timestamp_local":["2026-12-09 15:53:04"],"zip_code":["92704"],"batch_size":1}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = scanTopLevelJSONKeys(payload)
	}
}
