package influxql

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/influxql/buffered"
	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/influxql/querydata"
	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/influxql/util"
	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/models"
)

const simpleSeriesJSON = `{"results":[{"statement_id":0,"series":[{"name":"cpu","columns":["time","mean"],"values":[[1625097600000,42.5]]}]}]}`

// closeSpy records whether the response body was closed by parseResponse.
type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error {
	c.closed = true
	return nil
}

func httpResponse(body string, statusCode int, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode: statusCode,
		Header:     header,
		Body:       &closeSpy{Reader: strings.NewReader(body)},
	}
}

// parserStrategies lists every parser that NewExecutor can select.
var parserStrategies = map[string]responseParser{
	"buffered":  buffered.ResponseParse,
	"streaming": querydata.ResponseParse,
}

func TestParseResponseStrategies(t *testing.T) {
	for name, parse := range parserStrategies {
		t.Run(name, func(t *testing.T) {
			t.Run("parses a series response", func(t *testing.T) {
				e := &Executor{parse: parse}
				res := httpResponse(simpleSeriesJSON, http.StatusOK, nil)

				dr := e.parseResponse(context.Background(), res, &models.Query{RefID: "A"})

				require.NoError(t, dr.Error)
				require.Len(t, dr.Frames, 1)
			})

			t.Run("maps an influxdb error body", func(t *testing.T) {
				e := &Executor{parse: parse}
				res := httpResponse(`{"error":"bad thing"}`, http.StatusBadRequest, nil)

				dr := e.parseResponse(context.Background(), res, &models.Query{RefID: "A"})

				require.Error(t, dr.Error)
				require.Contains(t, dr.Error.Error(), "bad thing")
			})

			t.Run("closes the response body", func(t *testing.T) {
				e := &Executor{parse: parse}
				res := httpResponse(simpleSeriesJSON, http.StatusOK, nil)

				e.parseResponse(context.Background(), res, &models.Query{RefID: "A"})

				spy, ok := res.Body.(*closeSpy)
				require.True(t, ok)
				require.True(t, spy.closed)
			})
		})
	}
}

func TestParseResponseStampsCustomMetadata(t *testing.T) {
	header := http.Header{}
	header.Set("x-grafana-meta-add-region", "eu-west")
	e := &Executor{parse: buffered.ResponseParse}
	res := httpResponse(simpleSeriesJSON, http.StatusOK, header)

	dr := e.parseResponse(context.Background(), res, &models.Query{RefID: "A"})

	require.NoError(t, dr.Error)
	require.Len(t, dr.Frames, 1)
	require.Equal(t, map[string]any{"region": "eu-west"}, dr.Frames[0].Meta.Custom)
}

func TestParseResponseLogsFormatReturnsOneFrame(t *testing.T) {
	body := `{"results":[{"statement_id":0,"series":[
		{"name":"syslog","tags":{"host":"a"},"columns":["time","message","level","code"],"values":[[1000,"started",null,1],[2000,"failed",null,2]]},
		{"name":"syslog","tags":{"host":"b"},"columns":["time","message","level","code"],"values":[[3000,"stopped","info",null]]}
	]}]}`

	for name, parse := range parserStrategies {
		t.Run(name, func(t *testing.T) {
			e := &Executor{parse: parse}

			dr := e.parseResponse(context.Background(), httpResponse(body, http.StatusOK, nil), &models.Query{RefID: "A", ResultFormat: "logs"})

			require.NoError(t, dr.Error)
			require.Len(t, dr.Frames, 1)
			frame := dr.Frames[0]
			require.Equal(t, util.LogsVisType, frame.Meta.PreferredVisualization)

			// Grafana reads the log line from the first string field, so the
			// selected columns have to come before the tags.
			var names []string
			for _, field := range frame.Fields {
				names = append(names, field.Name)
			}
			require.Equal(t, []string{"Time", "message", "level", "code", "host"}, names)

			column := func(i int) []any {
				values := make([]any, 0, frame.Fields[i].Len())
				for row := range frame.Fields[i].Len() {
					v, _ := frame.Fields[i].ConcreteAt(row)
					values = append(values, v)
				}
				return values
			}
			require.Equal(t, []any{time.UnixMilli(1000).UTC(), time.UnixMilli(2000).UTC(), time.UnixMilli(3000).UTC()}, column(0))
			require.Equal(t, []any{"started", "failed", "stopped"}, column(1))
			require.Equal(t, []any{"", "", "info"}, column(2))
			require.Equal(t, []any{1.0, 2.0, 0.0}, column(3))
			require.Equal(t, []any{"a", "a", "b"}, column(4))
		})
	}
}

func TestParseResponseWideFormatsWithUnevenSeries(t *testing.T) {
	tests := map[string]string{
		"first series is empty":          `{"name":"s","tags":{"h":"a"},"columns":["time","m"],"values":[]},{"name":"s","tags":{"h":"b"},"columns":["time","m"],"values":[[1000,"x"]]}`,
		"column type differs per series": `{"name":"s","tags":{"h":"a"},"columns":["time","m"],"values":[[1000,"x"]]},{"name":"s","tags":{"h":"b"},"columns":["time","m"],"values":[[2000,true]]}`,
	}

	for name, series := range tests {
		for _, format := range []string{"table", "logs"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				e := &Executor{parse: querydata.ResponseParse}
				body := `{"results":[{"statement_id":0,"series":[` + series + `]}]}`

				dr := e.parseResponse(context.Background(), httpResponse(body, http.StatusOK, nil), &models.Query{RefID: "A", ResultFormat: format})

				require.NoError(t, dr.Error)
				require.Len(t, dr.Frames, 1)
				field, _ := dr.Frames[0].FieldByName("m")
				require.NotNil(t, field)
				require.Equal(t, data.FieldTypeNullableString, field.Type())
				v, ok := field.ConcreteAt(0)
				require.True(t, ok)
				require.Equal(t, "x", v)
				_, err := dr.Frames[0].RowLen()
				require.NoError(t, err)
			})
		}
	}
}

func TestParseResponseLogsFormatWithoutTimeColumn(t *testing.T) {
	body := `{"results":[{"statement_id":0,"series":[
		{"name":"build","columns":["Branch","Version"],"values":[["1.8","1.8.10"]]},
		{"name":"config","columns":["bind-address"],"values":[["127.0.0.1:8088"]]}
	]}]}`

	for name, parse := range parserStrategies {
		t.Run(name, func(t *testing.T) {
			e := &Executor{parse: parse}

			dr := e.parseResponse(context.Background(), httpResponse(body, http.StatusOK, nil), &models.Query{RefID: "A", ResultFormat: "logs"})

			require.NoError(t, dr.Error)
			require.Len(t, dr.Frames, 2)
		})
	}
}
