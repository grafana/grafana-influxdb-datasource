package querydata

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/grafana/grafana-plugin-sdk-go/experimental"
	"github.com/influxdata/influxql"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/models"
)

const (
	shouldUpdate = false
	testPath     = "../testdata"
)

func readJsonFile(filePath string) io.ReadCloser {
	bytes, err := os.ReadFile(filepath.Join(testPath, filepath.Clean(filePath)+".json"))
	if err != nil {
		panic(fmt.Sprintf("cannot read the file: %s", filePath))
	}

	return io.NopCloser(strings.NewReader(string(bytes)))
}

func generateQuery(query, resFormat, alias string) *models.Query {
	statement, _ := influxql.ParseStatement(query)
	return &models.Query{
		RawQuery:     query,
		UseRawQuery:  true,
		Alias:        alias,
		ResultFormat: resFormat,
		Statement:    statement,
	}
}

var testFiles = []string{
	"all_values_are_null",
	"influx_select_all_from_cpu",
	"one_measurement_with_two_columns",
	"response_with_weird_tag",
	"some_values_are_null",
	"simple_response",
	"multiple_series_with_tags_and_multiple_columns",
	"multiple_series_with_tags",
	"empty_response",
	"metric_find_queries",
	"show_tag_values_response",
	"retention_policy",
	"simple_response_with_diverse_data_types",
	"multiple_measurements",
	"string_column_with_null_value",
	"string_column_with_null_value2",
	"many_columns",
	"response_with_nil_bools_and_nil_strings",
	"invalid_value_format",
}

func TestReadInfluxAsTimeSeries(t *testing.T) {
	for _, f := range testFiles {
		t.Run(f, runScenario(f, "time_series"))
	}
}

func TestReadInfluxAsTable(t *testing.T) {
	for _, f := range testFiles {
		t.Run(f, runScenario(f, "table"))
	}
}

func runScenario(tf string, resultFormat string) func(t *testing.T) {
	return func(t *testing.T) {
		f := readJsonFile(tf)

		query := generateQuery("Test raw query", resultFormat, "")

		runQuery(t, f, tf, resultFormat, query)
	}
}

func runQuery(t *testing.T, f io.ReadCloser, tf string, rf string, query *models.Query) {
	rsp := ResponseParse(f, 200, query)

	if strings.Contains(tf, "error") {
		require.Error(t, rsp.Error)
		return
	}
	require.NoError(t, rsp.Error)

	fname := tf + "." + rf + ".golden"
	experimental.CheckGoldenJSONResponse(t, testPath, fname, rsp, shouldUpdate)
}

func TestParsingAsTimeSeriesWithoutTimeColumn(t *testing.T) {
	t.Run("cardinality", func(t *testing.T) {
		f, err := os.Open(path.Join(testPath, filepath.Clean("cardinality.json")))
		require.NoError(t, err)

		query := generateQuery(`SHOW TAG VALUES CARDINALITY with key = "host"`, "time_series", "")

		runQuery(t, f, "cardinality", "time_series", query)
	})

	t.Run("create frames for tag values and without time column even the query string has cardinality as string", func(t *testing.T) {
		res := ResponseParse(readJsonFile("show_tag_values_response"), 200, generateQuery("SHOW TAG VALUES FROM custom_influxdb_cardinality WITH KEY = \"database\"", "time_series", ""))
		require.NoError(t, res.Error)
		require.Equal(t, "Value", res.Frames[0].Fields[0].Name)
		require.Equal(t, "cpu-total", *res.Frames[0].Fields[0].At(0).(*string))
	})
}

func TestInfluxDBStreamingParser(t *testing.T) {
	t.Run("Influxdb response parser with error message", func(t *testing.T) {
		result := ResponseParse(readJsonFile("invalid_response"), 400, generateQuery("Test raw query", "time_series", ""))
		require.Nil(t, result.Frames)
		require.EqualError(t, result.Error, "InfluxDB returned error: failed to parse query: found WERE, expected ; at line 1, char 38")
	})

	t.Run("non-JSON error response includes HTTP status and body excerpt", func(t *testing.T) {
		result := ResponseParse(
			io.NopCloser(strings.NewReader("<html>502 Bad Gateway</html>")),
			502,
			generateQuery("Test raw query", "time_series", ""),
		)

		require.Nil(t, result.Frames)
		require.EqualError(t, result.Error, "InfluxDB returned error: HTTP 502 Bad Gateway: <html>502 Bad Gateway</html>")
		require.Equal(t, backend.ErrorSourceFromHTTPStatus(502), result.ErrorSource)
	})

	t.Run("2xx non-JSON response is classified as downstream", func(t *testing.T) {
		result := ResponseParse(
			io.NopCloser(strings.NewReader("not json")),
			200,
			generateQuery("Test raw query", "time_series", ""),
		)

		require.Nil(t, result.Frames)
		require.EqualError(t, result.Error, "InfluxDB returned error: HTTP 200 OK: not json")
		require.Equal(t, backend.ErrorSourceDownstream, result.ErrorSource)
	})

	t.Run("2xx body read error is wrapped beside the excerpt", func(t *testing.T) {
		tests := []struct {
			name    string
			body    string
			cause   error
			wantErr string
		}{
			{
				name:    "body cut short",
				body:    `{"results":[`,
				cause:   io.ErrUnexpectedEOF,
				wantErr: `unexpected EOF: {"results":[`,
			},
			{
				name:    "timeout mid-body",
				body:    `{"results":[`,
				cause:   context.DeadlineExceeded,
				wantErr: `context deadline exceeded: {"results":[`,
			},
			{
				name:    "read fails before any bytes",
				cause:   context.DeadlineExceeded,
				wantErr: "context deadline exceeded",
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				body := io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(tc.cause))
				result := ResponseParse(io.NopCloser(body), 200, generateQuery("Test raw query", "time_series", ""))

				require.Nil(t, result.Frames)
				require.ErrorIs(t, result.Error, tc.cause)
				require.EqualError(t, result.Error, tc.wantErr)
				require.Equal(t, backend.ErrorSourceDownstream, result.ErrorSource)
			})
		}
	})
}

func TestStreamingParserTableFormatTagColumns(t *testing.T) {
	var series []string
	for i := range 20 {
		series = append(series, fmt.Sprintf(`{"name":"cpu","tags":{"host":"h%d","region":"r%d"},"columns":["time","mean"],"values":[[%d,1.5]]}`, i, i, 1000*(i+1)))
	}
	body := `{"results":[{"statement_id":0,"series":[` + strings.Join(series, ",") + `]}]}`

	rsp := ResponseParse(io.NopCloser(strings.NewReader(body)), 200, generateQuery("Test raw query", "table", ""))

	require.NoError(t, rsp.Error)
	require.Len(t, rsp.Frames, 1)
	frame := rsp.Frames[0]
	host, _ := frame.FieldByName("host")
	region, _ := frame.FieldByName("region")
	require.NotNil(t, host)
	require.NotNil(t, region)
	require.Equal(t, 20, frame.Rows())
	for i := range 20 {
		require.Equal(t, fmt.Sprintf("h%d", i), *host.At(i).(*string), "host in row %d", i)
		require.Equal(t, fmt.Sprintf("r%d", i), *region.At(i).(*string), "region in row %d", i)
	}
}

func TestStreamingParserStatementError(t *testing.T) {
	body := `{"results":[{"statement_id":0,"error":"database not found: mydb"}]}`
	for _, format := range []string{"time_series", "table", "logs"} {
		t.Run(format, func(t *testing.T) {
			rsp := ResponseParse(io.NopCloser(strings.NewReader(body)), 200, generateQuery("Test raw query", format, ""))

			require.EqualError(t, rsp.Error, "database not found: mydb")
			require.Equal(t, backend.ErrorSourceDownstream, rsp.ErrorSource)
			require.Empty(t, rsp.Frames)
		})
	}
}

func TestStreamingParserTopLevelErrorIsDownstream(t *testing.T) {
	rsp := ResponseParse(readJsonFile("error_on_top_level_response"), 200, generateQuery("Test raw query", "time_series", ""))

	require.EqualError(t, rsp.Error, "error parsing query: found THING")
	require.Equal(t, backend.ErrorSourceDownstream, rsp.ErrorSource)
	require.Equal(t, data.Frames(nil), rsp.Frames)
}

func TestStreamingParserEmptyResults(t *testing.T) {
	emptyBodies := []struct {
		name string
		body string
	}{
		{name: "empty results array", body: `{"results":[]}`},
		{name: "null results", body: `{"results":null}`},
		{name: "empty object", body: `{}`},
	}

	for _, tc := range emptyBodies {
		t.Run(tc.name, func(t *testing.T) {
			rsp := ResponseParse(
				io.NopCloser(strings.NewReader(tc.body)),
				200,
				generateQuery("Test raw query", "time_series", ""),
			)

			require.NotNil(t, rsp)
			require.NoError(t, rsp.Error)
			require.Empty(t, rsp.Frames)
		})
	}

	t.Run("code and message envelope on 2xx is a downstream error", func(t *testing.T) {
		rsp := ResponseParse(
			io.NopCloser(strings.NewReader(`{"code":"bad_request","message":"something broke"}`)),
			200,
			generateQuery("Test raw query", "time_series", ""),
		)

		require.NotNil(t, rsp)
		require.EqualError(t, rsp.Error, "something broke")
		require.Equal(t, backend.ErrorSourceDownstream, rsp.ErrorSource)
		require.Empty(t, rsp.Frames)
	})
}
