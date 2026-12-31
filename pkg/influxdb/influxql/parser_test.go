package influxql

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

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

func TestParseResponseSetsMetaOnEveryFrame(t *testing.T) {
	body := `{"results":[{"statement_id":0,"series":[
		{"name":"cpu","tags":{"host":"a"},"columns":["time","mean","max"],"values":[[1000,1,2]]},
		{"name":"cpu","tags":{"host":"b"},"columns":["time","mean","max"],"values":[[1000,3,4]]}
	]}]}`
	header := http.Header{}
	header.Set("x-grafana-meta-add-region", "eu-west")

	for name, parse := range parserStrategies {
		t.Run(name, func(t *testing.T) {
			e := &Executor{parse: parse}
			res := httpResponse(body, http.StatusOK, header)

			dr := e.parseResponse(context.Background(), res, &models.Query{RefID: "A", RawQuery: "SELECT 1", ResultFormat: "time_series"})

			require.NoError(t, dr.Error)
			require.Len(t, dr.Frames, 4)
			for _, frame := range dr.Frames {
				require.NotNil(t, frame.Meta, frame.Name)
				require.Equal(t, "SELECT 1", frame.Meta.ExecutedQueryString)
				require.Equal(t, util.GraphVisType, frame.Meta.PreferredVisualization)
				require.Equal(t, map[string]any{"region": "eu-west"}, frame.Meta.Custom)
			}
		})
	}
}
