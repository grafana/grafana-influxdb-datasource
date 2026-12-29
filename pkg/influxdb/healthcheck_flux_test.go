package influxdb

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/stretchr/testify/require"
)

var fromBucketExp = regexp.MustCompile(`from\(bucket: "([^"]*)"\)`)

// fakeInfluxDB copies how InfluxDB 2 answers buckets() for a token that can only read some of the buckets.
type fakeInfluxDB struct {
	buckets  []string
	readable map[string]bool
	queries  []string
}

func (f *fakeInfluxDB) listBuckets() []string {
	const pageSize = 20
	var found []string
	for offset := 0; ; offset += pageSize {
		page := f.buckets[min(offset, len(f.buckets)):min(offset+pageSize, len(f.buckets))]
		readableInPage := 0
		for _, name := range page {
			if f.readable[name] {
				readableInPage++
				found = append(found, name)
			}
		}
		// The page is filtered by permission before InfluxDB checks whether it was the last one.
		if readableInPage < pageSize {
			return found
		}
	}
}

func (f *fakeInfluxDB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var request struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(body, &request)
	f.queries = append(f.queries, request.Query)

	if match := fromBucketExp.FindStringSubmatch(request.Query); match != nil {
		if !f.readable[match[1]] {
			writeInfluxError(w, http.StatusNotFound, "not found", fmt.Sprintf("could not find bucket %q", match[1]))
		}
		// A bucket without recent points gives an empty body.
		return
	}

	found := f.listBuckets()
	if len(found) == 0 {
		writeInfluxError(w, http.StatusNotFound, "not found", "no buckets found in organization c678d3a458299f4e")
		return
	}
	var csv strings.Builder
	csv.WriteString("#datatype,string,long,string\n#group,false,false,false\n#default,_result,,\n,result,table,name\n")
	for _, name := range found {
		fmt.Fprintf(&csv, ",,0,%s\n", name)
	}
	_, _ = io.WriteString(w, csv.String())
}

func writeInfluxError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
}

func checkFluxHealthAgainst(t *testing.T, handler http.Handler, defaultBucket string) *backend.CheckHealthResult {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	ds := GetMockDataSource(influxVersionFlux, RoundTripper{})
	ds.info.HTTPClient = server.Client()
	ds.info.URL = server.URL
	ds.info.DefaultBucket = defaultBucket

	res, err := ds.CheckHealth(t.Context(), &backend.CheckHealthRequest{})
	require.NoError(t, err)
	return res
}

func TestCheckFluxHealthBucketVisibility(t *testing.T) {
	bucketNames := func(count int) []string {
		names := make([]string, count)
		for i := range names {
			names[i] = fmt.Sprintf("bucket-%03d", i+1)
		}
		return names
	}

	tests := []struct {
		name          string
		bucketCount   int
		readable      []string // nil means every bucket
		defaultBucket string
		status        backend.HealthStatus
		message       string
		queryCount    int
	}{
		{"one bucket", 1, nil, "bucket-001", backend.HealthStatusOk, "datasource is working. 1 buckets found", 1},
		{"a full page", 20, nil, "bucket-020", backend.HealthStatusOk, "datasource is working. 20 buckets found", 1},
		{"one more than a page", 21, nil, "bucket-021", backend.HealthStatusOk, "datasource is working. 21 buckets found", 1},
		{"many pages", 150, nil, "bucket-150", backend.HealthStatusOk, "datasource is working. 150 buckets found", 1},
		{"token limited to a bucket on the first page", 150, []string{"bucket-020"}, "bucket-020", backend.HealthStatusOk, "datasource is working. 1 buckets found", 1},
		{"token limited to the first bucket of the second page", 21, []string{"bucket-021"}, "bucket-021", backend.HealthStatusOk, "datasource is working. default bucket found", 2},
		{"token limited to a bucket on a later page", 150, []string{"bucket-150"}, "bucket-150", backend.HealthStatusOk, "datasource is working. default bucket found", 2},
		{"token cannot read the default bucket", 150, []string{"bucket-150"}, "bucket-149", backend.HealthStatusError, `not found: could not find bucket "bucket-149" error reading default bucket`, 2},
		{"no default bucket to try", 150, []string{"bucket-150"}, "", backend.HealthStatusError, "not found: no buckets found in organization c678d3a458299f4e error reading buckets", 1},
		{"organization without buckets", 0, nil, "missing", backend.HealthStatusError, `not found: could not find bucket "missing" error reading default bucket`, 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			influx := &fakeInfluxDB{buckets: bucketNames(tt.bucketCount), readable: map[string]bool{}}
			readable := tt.readable
			if readable == nil {
				readable = influx.buckets
			}
			for _, name := range readable {
				influx.readable[name] = true
			}

			res := checkFluxHealthAgainst(t, influx, tt.defaultBucket)

			require.Equal(t, tt.message, res.Message)
			require.Equal(t, tt.status, res.Status)
			require.Len(t, influx.queries, tt.queryCount)
		})
	}
}

func TestCheckFluxHealthKeepsOtherErrors(t *testing.T) {
	requests := 0
	res := checkFluxHealthAgainst(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		writeInfluxError(w, http.StatusUnauthorized, "unauthorized", "unauthorized access")
	}), "bucket-001")

	require.Equal(t, backend.HealthStatusError, res.Status)
	require.Equal(t, "unauthorized: unauthorized access error reading buckets", res.Message)
	require.Equal(t, 1, requests)
}
