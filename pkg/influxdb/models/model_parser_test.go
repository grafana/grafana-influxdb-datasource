package models

import (
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/stretchr/testify/require"
)

func parseAndBuild(t *testing.T, json string) string {
	t.Helper()
	query := backend.DataQuery{
		JSON:     []byte(json),
		Interval: 10 * time.Second,
		TimeRange: backend.TimeRange{
			From: time.UnixMilli(1000),
			To:   time.UnixMilli(2000),
		},
	}
	res, err := QueryParse(query, backend.NewLoggerWith("logger", "test"))
	require.NoError(t, err)
	rawQuery, err := res.Build(&backend.QueryDataRequest{Queries: []backend.DataQuery{query}})
	require.NoError(t, err)
	return rawQuery
}

func TestQueryParseBuilderDefaults(t *testing.T) {
	const where = ` FROM "cpu" WHERE time >= 1000ms and time <= 2000ms`

	tests := []struct {
		name     string
		json     string
		expected string
	}{
		{
			name:     "absent select and groupBy",
			json:     `{"refId":"A","measurement":"cpu"}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY time(10s) fill(null)`,
		},
		{
			name:     "null select and groupBy",
			json:     `{"measurement":"cpu","select":null,"groupBy":null}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY time(10s) fill(null)`,
		},
		{
			name:     "absent select only",
			json:     `{"measurement":"cpu","groupBy":[{"type":"tag","params":["host"]}]}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY "host"`,
		},
		{
			name:     "absent groupBy only",
			json:     `{"measurement":"cpu","select":[[{"type":"field","params":["usage"]},{"type":"max","params":[]}]]}`,
			expected: `SELECT max("usage")` + where + ` GROUP BY time(10s) fill(null)`,
		},
		{
			name:     "empty groupBy",
			json:     `{"measurement":"cpu","groupBy":[]}`,
			expected: `SELECT mean("value")` + where,
		},
		{
			name:     "empty select",
			json:     `{"measurement":"cpu","select":[],"groupBy":[]}`,
			expected: `SELECT ` + where,
		},
		{
			name:     "groupBy parts without params",
			json:     `{"measurement":"cpu","groupBy":[{"type":"time"},{"type":"tag"},{"type":"fill"}]}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY time(10s), "tag" fill(null)`,
		},
		{
			name:     "groupBy parts with null params",
			json:     `{"measurement":"cpu","groupBy":[{"type":"time","params":null},{"type":"fill","params":null}]}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY time(10s) fill(null)`,
		},
		{
			name:     "groupBy parts with empty params",
			json:     `{"measurement":"cpu","groupBy":[{"type":"time","params":[]},{"type":"fill","params":[]}]}`,
			expected: `SELECT mean("value")` + where + ` GROUP BY time() fill()`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, parseAndBuild(t, tt.json))
		})
	}

	selectors := map[string]string{
		"mean":                    `mean("value")`,
		"derivative":              `derivative("value", 10s)`,
		"non_negative_derivative": `non_negative_derivative("value", 10s)`,
		"elapsed":                 `elapsed("value", 10s)`,
		"moving_average":          `moving_average("value", 10)`,
		"holt_winters":            `holt_winters("value", 10, 2)`,
		"holt_winters_with_fit":   `holt_winters_with_fit("value", 10, 2)`,
		"bottom":                  `bottom("value", 3)`,
		"top":                     `top("value", 3)`,
		"percentile":              `percentile("value", 95)`,
		"math":                    `"value"  / 100`,
		"alias":                   `"value" AS "alias"`,
	}
	for typ, expected := range selectors {
		t.Run("select part "+typ+" without params", func(t *testing.T) {
			json := `{"measurement":"cpu","groupBy":[],"select":[[{"type":"field"},{"type":"` + typ + `"}]]}`
			require.Equal(t, `SELECT `+expected+where, parseAndBuild(t, json))
		})
	}
}

func TestQueryParseDefaultParamsAreNotShared(t *testing.T) {
	const json = `{"measurement":"cpu"}`

	first, err := QueryParse(backend.DataQuery{JSON: []byte(json)}, nil)
	require.NoError(t, err)
	for _, part := range append([]*QueryPart{&(*first.Selects[0])[0]}, first.GroupBy...) {
		part.Params[0] = "changed"
	}

	require.Equal(t,
		`SELECT mean("value") FROM "cpu" WHERE time >= 1000ms and time <= 2000ms GROUP BY time(10s) fill(null)`,
		parseAndBuild(t, json))
}

func TestInfluxdbQueryParser_Parse(t *testing.T) {
	t.Run("can parse influxdb json model", func(t *testing.T) {
		json := `
        {
        "groupBy": [
          {
            "params": [
              "$interval"
            ],
            "type": "time"
          },
          {
            "params": [
              "datacenter"
            ],
            "type": "tag"
          },
          {
            "params": [
              "none"
            ],
            "type": "fill"
          }
        ],
        "measurement": "logins.count",
        "tz": "Europe/Paris",
        "limit": "1",
        "slimit": "1",
        "orderByTime": "ASC",
        "policy": "default",
        "refId": "B",
        "resultFormat": "time_series",
        "select": [
          [
            {
              "type": "field",
              "params": [
                "value"
              ]
            },
            {
              "type": "count",
              "params": []
            }
          ],
          [
            {
              "type": "field",
              "params": [
                "value"
              ]
            },
            {
              "type": "bottom",
              "params": [
                3
              ]
            }
          ],
          [
            {
              "type": "field",
              "params": [
                "value"
              ]
            },
            {
              "type": "mean",
              "params": []
            },
            {
              "type": "math",
              "params": [
                " / 100"
              ]
            }
          ]
        ],
        "alias": "series alias",
        "tags": [
          {
            "key": "datacenter",
            "operator": "=",
            "value": "America"
          },
          {
            "condition": "OR",
            "key": "hostname",
            "operator": "=",
            "value": "server1"
          }
        ]
      }
      `

		query := backend.DataQuery{
			JSON:     []byte(json),
			Interval: time.Second * 20,
		}

		res, err := QueryParse(query, nil)
		require.NoError(t, err)
		require.Len(t, res.GroupBy, 3)
		require.Len(t, res.Selects, 3)
		require.Len(t, res.Tags, 2)
		require.Equal(t, "Europe/Paris", res.Tz)
		require.Equal(t, "1", res.Limit)
		require.Equal(t, "1", res.Slimit)
		require.Equal(t, "ASC", res.OrderByTime)
		require.Equal(t, time.Second*20, res.Interval)
		require.Equal(t, "series alias", res.Alias)
	})

	t.Run("can parse raw query json model", func(t *testing.T) {
		json := `
      {
        "groupBy": [
          {
            "params": [
              "$interval"
            ],
            "type": "time"
          },
          {
            "params": [
              "null"
            ],
            "type": "fill"
          }
        ],
        "interval": ">10s",
        "policy": "default",
        "query": "SELECT \"value\" FROM \"measurement\"",
        "rawQuery": true,
        "refId": "A",
        "resultFormat": "time_series",
        "select": [
          [
            {
              "params": [
                "value"
              ],
              "type": "field"
            },
            {
              "params": [

              ],
              "type": "mean"
            }
          ]
        ],
        "tags": [

        ]
      }
      `

		query := backend.DataQuery{
			JSON:     []byte(json),
			Interval: time.Second * 10,
		}

		res, err := QueryParse(query, nil)
		require.NoError(t, err)
		require.Equal(t, `SELECT "value" FROM "measurement"`, res.RawQuery)
		require.Len(t, res.GroupBy, 2)
		require.Len(t, res.Selects, 1)
		require.Empty(t, res.Tags)
		require.Equal(t, time.Second*10, res.Interval)
	})

	t.Run("will enforce a minInterval of 1 millisecond", func(t *testing.T) {
		json := `
      {
        "query": "SELECT \"value\" FROM \"measurement\"",
        "rawQuery": true,
        "resultFormat": "time_series"
      }
      `

		query := backend.DataQuery{
			JSON:     []byte(json),
			Interval: time.Millisecond * 0,
		}

		res, err := QueryParse(query, nil)
		require.NoError(t, err)
		require.Equal(t, time.Millisecond*1, res.Interval)
	})
}
