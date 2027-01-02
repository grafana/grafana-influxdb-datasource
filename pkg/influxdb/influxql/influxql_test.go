package influxql

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/grafana-plugin-sdk-go/config"

	"github.com/grafana/grafana-influxdb-datasource/pkg/influxdb/models"
)

// roundTripperFunc lets us stub an *http.Client transport in tests.
type roundTripperFunc func(req *http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestExecutorExecute_httpConnectionFailureIsDownstream(t *testing.T) {
	// Simulate a transport-level failure (e.g. a TLS handshake error) from
	// the request to the InfluxDB /query endpoint.
	connErr := errors.New("remote error: tls: internal error")
	dsInfo := &models.DatasourceInfo{
		URL:      "http://influxdb:1337",
		DbName:   "testdb",
		HTTPMode: "GET",
		HTTPClient: &http.Client{
			Transport: roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, connErr
			}),
		},
	}

	queryJSON, err := json.Marshal(map[string]any{
		"query":    "SELECT * FROM testdb",
		"rawQuery": true,
	})
	require.NoError(t, err)

	executor, err := NewExecutor(context.Background(), nil, dsInfo)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, executor.Close()) })

	res := executor.Execute(context.Background(), backend.DataQuery{
		RefID: "A",
		JSON:  queryJSON,
	})

	require.Error(t, res.Error)
	assert.ErrorContains(t, res.Error, connErr.Error())
	assert.Equal(t, backend.ErrorSourceDownstream, res.ErrorSource)
}

type staticRoundTripper struct {
	body   string
	status int
}

func (s *staticRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: s.status,
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Header:     http.Header{},
	}, nil
}

func TestExecutorExecute(t *testing.T) {
	body := `{"results":[{"statement_id":0,"series":[{"name":"cpu","columns":["time","value"],"values":[[1622505600000,42]]}]}]}`
	dsInfo := &models.DatasourceInfo{
		URL:        "http://influx.example",
		DbName:     "fixtures",
		HTTPMode:   "POST",
		HTTPClient: &http.Client{Transport: &staticRoundTripper{body: body, status: http.StatusOK}},
	}

	executor, err := NewExecutor(context.Background(), nil, dsInfo)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, executor.Close()) })

	res := executor.Execute(context.Background(), backend.DataQuery{
		RefID: "A",
		JSON:  []byte(`{"query": "SELECT value FROM cpu", "rawQuery": true}`),
	})

	require.NoError(t, res.Error)
	require.NotEmpty(t, res.Frames)
}

func TestExecutorExecuteAlwaysReportsExecutedQuery(t *testing.T) {
	respond := func(status int, body string) http.RoundTripper {
		return &staticRoundTripper{body: body, status: status}
	}
	tests := []struct {
		name      string
		transport http.RoundTripper
		httpMode  string
		err       string
		source    backend.ErrorSource
		frames    int
	}{
		{
			name:      "data",
			transport: respond(http.StatusOK, `{"results":[{"statement_id":0,"series":[{"name":"cpu","columns":["time","mean","max"],"values":[[1622505600000,1,2]]}]}]}`),
			frames:    2,
		},
		{
			name:      "empty result",
			transport: respond(http.StatusOK, `{"results":[{"statement_id":0}]}`),
			frames:    1,
		},
		{
			name:      "statement error",
			transport: respond(http.StatusOK, `{"results":[{"statement_id":0,"error":"field type conflict"}]}`),
			err:       "field type conflict",
			source:    backend.ErrorSourceDownstream,
			frames:    1,
		},
		{
			name:      "HTTP error",
			transport: respond(http.StatusInternalServerError, `{"error":"engine is closed"}`),
			err:       "InfluxDB returned error: engine is closed",
			source:    backend.ErrorSourceFromHTTPStatus(http.StatusInternalServerError),
			frames:    1,
		},
		{
			name: "transport failure",
			transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			}),
			err:    "connection refused",
			source: backend.ErrorSourceDownstream,
			frames: 1,
		},
		{
			name:     "invalid request",
			httpMode: "PUT",
			err:      ErrInvalidHttpMode.Error(),
			source:   backend.ErrorSourceDownstream,
			frames:   1,
		},
	}

	for parser, toggles := range map[string]string{"buffered": "", "streaming": "influxqlStreamingParser"} {
		for _, tt := range tests {
			t.Run(parser+"/"+tt.name, func(t *testing.T) {
				ctx := config.WithGrafanaConfig(context.Background(), config.NewGrafanaCfg(map[string]string{
					"GF_INSTANCE_FEATURE_TOGGLES_ENABLE": toggles,
				}))
				httpMode := tt.httpMode
				if httpMode == "" {
					httpMode = "POST"
				}
				executor, err := NewExecutor(ctx, nil, &models.DatasourceInfo{
					URL:        "http://influx.example",
					HTTPMode:   httpMode,
					HTTPClient: &http.Client{Transport: tt.transport},
				})
				require.NoError(t, err)

				res := executor.Execute(ctx, backend.DataQuery{
					RefID:     "A",
					Interval:  10 * time.Second,
					TimeRange: backend.TimeRange{From: time.UnixMilli(1000), To: time.UnixMilli(2000)},
					JSON:      []byte(`{"query": "SELECT mean(value), max(value) FROM cpu WHERE $timeFilter GROUP BY time($__interval)", "rawQuery": true}`),
				})

				if tt.err == "" {
					require.NoError(t, res.Error)
				} else {
					require.ErrorContains(t, res.Error, tt.err)
				}
				require.Equal(t, tt.source, res.ErrorSource)
				require.Zero(t, res.Status)
				require.Len(t, res.Frames, tt.frames)
				require.NotNil(t, res.Frames[0].Meta)
				require.Equal(t,
					"SELECT mean(value), max(value) FROM cpu WHERE time >= 1000ms and time <= 2000ms GROUP BY time(10s)",
					res.Frames[0].Meta.ExecutedQueryString)
			})
		}
	}
}

func TestExecutorExecuteBadQueryJSON(t *testing.T) {
	dsInfo := &models.DatasourceInfo{
		URL:        "http://influx.example",
		HTTPMode:   "POST",
		HTTPClient: &http.Client{Transport: &staticRoundTripper{body: "{}", status: http.StatusOK}},
	}
	executor, err := NewExecutor(context.Background(), nil, dsInfo)
	require.NoError(t, err)

	res := executor.Execute(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{invalid`)})

	require.Error(t, res.Error)
	require.Equal(t, backend.ErrorSourceDownstream, res.ErrorSource)
}

func TestExecutor_createRequest(t *testing.T) {
	logger := backend.NewLoggerWith("logger", "tsdb.influx_influxql_test")
	datasource := &models.DatasourceInfo{
		URL:      "http://awesome-influxdb:1337",
		DbName:   "awesome-db",
		HTTPMode: "GET",
	}
	query := "SELECT awesomeness FROM somewhere"

	t.Run("createRequest with GET httpMode", func(t *testing.T) {
		req, err := createRequest(context.Background(), logger, datasource, query, defaultRetentionPolicy)

		require.NoError(t, err)

		assert.Equal(t, "GET", req.Method)

		q := req.URL.Query().Get("q")
		assert.Equal(t, query, q)

		assert.Nil(t, req.Body)
	})

	t.Run("createRequest with POST httpMode", func(t *testing.T) {
		datasource.HTTPMode = "POST"
		req, err := createRequest(context.Background(), logger, datasource, query, defaultRetentionPolicy)
		require.NoError(t, err)

		assert.Equal(t, "POST", req.Method)

		q := req.URL.Query().Get("q")
		assert.Empty(t, q)

		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)

		testBodyValues := url.Values{}
		testBodyValues.Add("q", query)
		testBody := testBodyValues.Encode()
		assert.Equal(t, testBody, string(body))
	})

	t.Run("createRequest with PUT httpMode", func(t *testing.T) {
		datasource.HTTPMode = "PUT"
		_, err := createRequest(context.Background(), logger, datasource, query, defaultRetentionPolicy)
		require.EqualError(t, err, ErrInvalidHttpMode.Error())
	})
}

func TestReadCustomMetadata(t *testing.T) {
	t.Run("should read nothing if no X-Grafana-Meta-Add-<Thing> header exists", func(t *testing.T) {
		header := http.Header{}
		header.Add("content-type", "text/html")
		header.Add("content-encoding", "gzip")
		res := &http.Response{
			Header: header,
		}
		result := readCustomMetadata(res)
		require.Nil(t, result)
	})

	t.Run("should read X-Grafana-Meta-Add-<Thing> header", func(t *testing.T) {
		header := http.Header{}
		header.Add("content-type", "text/html")
		header.Add("content-encoding", "gzip")
		header.Add("X-Grafana-Meta-Add-TestThing", "test1234")
		res := &http.Response{
			Header: header,
		}
		result := readCustomMetadata(res)
		expected := map[string]any{
			"testthing": "test1234",
		}
		require.NotNil(t, result)
		require.Equal(t, expected, result)
	})

	t.Run("should read multiple X-Grafana-Meta-Add-<Thing> header", func(t *testing.T) {
		header := http.Header{}
		header.Add("content-type", "text/html")
		header.Add("content-encoding", "gzip")
		header.Add("X-Grafana-Meta-Add-TestThing", "test111")
		header.Add("X-Grafana-Meta-Add-TestThing2", "test222")
		header.Add("X-Grafana-Meta-Add-Test-Other", "other")
		res := &http.Response{
			Header: header,
		}
		result := readCustomMetadata(res)
		expected := map[string]any{
			"testthing":  "test111",
			"testthing2": "test222",
			"test-other": "other",
		}
		require.NotNil(t, result)
		require.Equal(t, expected, result)
	})
}

// recordingLogger records the level of every log call.
type recordingLogger struct {
	levels *[]string
}

func (l recordingLogger) Debug(string, ...any)                   { *l.levels = append(*l.levels, "debug") }
func (l recordingLogger) Info(string, ...any)                    { *l.levels = append(*l.levels, "info") }
func (l recordingLogger) Warn(string, ...any)                    { *l.levels = append(*l.levels, "warn") }
func (l recordingLogger) Error(string, ...any)                   { *l.levels = append(*l.levels, "error") }
func (l recordingLogger) With(...any) log.Logger                 { return l }
func (l recordingLogger) Level() log.Level                       { return log.Debug }
func (l recordingLogger) FromContext(context.Context) log.Logger { return l }

func TestNewExecutorStreamingParserLogsNoInfo(t *testing.T) {
	var levels []string
	original := glog
	glog = recordingLogger{levels: &levels}
	t.Cleanup(func() { glog = original })
	ctx := config.WithGrafanaConfig(context.Background(), config.NewGrafanaCfg(map[string]string{
		"GF_INSTANCE_FEATURE_TOGGLES_ENABLE": "influxqlStreamingParser",
	}))

	e, err := NewExecutor(ctx, nil, &models.DatasourceInfo{})

	require.NoError(t, err)
	require.NotNil(t, e.parse)
	require.NotContains(t, levels, "info")
}
