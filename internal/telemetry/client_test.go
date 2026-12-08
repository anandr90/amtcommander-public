package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sampleBoundary int64 = 1760000040

const testMapping = `{"machine-1":{"job":"node-exporter","instance":"synthetic.example.test:9100","interface":"eth0"}}`

func testClient(t *testing.T, base, mapping string) *Client {
	t.Helper()
	client, err := New(base, mapping)
	if err != nil {
		t.Fatal(err)
	}
	client.now = func() time.Time { return time.Unix(sampleBoundary+43, 0) }
	t.Cleanup(client.http.CloseIdleConnections)
	return client
}

func writeMatrix(t *testing.T, response http.ResponseWriter, series ...[][]any) {
	t.Helper()
	result := make([]map[string]any, 0, len(series))
	for _, samples := range series {
		result = append(result, map[string]any{"values": samples})
	}
	err := json.NewEncoder(response).Encode(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "matrix", "result": result},
	})
	if err != nil {
		t.Errorf("write matrix: %v", err)
	}
}

func TestReadAssemblesExactQueriesAndAlignedSamples(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		query := request.URL.Query()
		expr := query.Get("query")
		start := sampleBoundary - 15*60
		if request.URL.Path != "/prometheus/api/v1/query_range" || request.Method != http.MethodGet ||
			query.Get("start") != strconv.FormatInt(start, 10) || query.Get("end") != strconv.FormatInt(sampleBoundary, 10) ||
			query.Get("step") != "60" || query.Get("timeout") != "2s" {
			t.Errorf("unexpected range request for %s", request.URL)
		}
		requireExpr := func(parts ...string) {
			for _, part := range parts {
				if !strings.Contains(expr, part) {
					t.Errorf("query %q omits %q", expr, part)
				}
			}
		}
		requireExpr("timestamp(", "<= 90")
		switch {
		case strings.Contains(expr, "node_cpu_seconds_total"):
			requireExpr(`job="node-exporter",instance="synthetic.example.test:9100",mode="idle"`, "avg(", "rate(", "[5m]", "100 * (1 - ")
			writeMatrix(t, response, [][]any{{start, "17.4"}, {start + 120, "0"}, {start + 180, "NaN"}, {start + 241, "7"}, {sampleBoundary, "21"}})
		case strings.Contains(expr, "node_memory_MemAvailable_bytes"):
			requireExpr("node_memory_MemTotal_bytes", "100 * (1 - ")
			writeMatrix(t, response, [][]any{{start, "55.8"}})
		case strings.Contains(expr, "node_network_receive_bytes_total"):
			requireExpr(`job="node-exporter",instance="synthetic.example.test:9100",device="eth0"`, "rate(", "[5m]", "* 8 / 1000000")
			writeMatrix(t, response, [][]any{{start, "0.8"}})
		case strings.Contains(expr, "node_network_transmit_bytes_total"):
			requireExpr(`job="node-exporter",instance="synthetic.example.test:9100",device="eth0"`, "rate(", "[5m]", "* 8 / 1000000")
			http.Error(response, "internal error body with private information", http.StatusServiceUnavailable)
		case strings.Contains(expr, "amtcommander_machine_power_state"):
			requireExpr(`job="amtcommander",machine_id="machine-1"`)
			writeMatrix(t, response, [][]any{{start, "1"}, {start + 120, "0"}, {start + 180, "2"}, {start + 240, "99"}})
		case strings.Contains(expr, "amtcommander_machine_last_success_timestamp_seconds"):
			requireExpr(`job="amtcommander",machine_id="machine-1"`, "time() - ")
			writeMatrix(t, response, [][]any{{start, "21.1"}, {start + 60, "9"}}, [][]any{{start + 60, "19"}, {start + 120, "130"}})
		default:
			t.Errorf("unexpected expression %q", expr)
			http.Error(response, "unknown query", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	client := testClient(t, server.URL+"/prometheus/", testMapping)
	report, err := client.Read(context.Background(), "machine-1", 15)
	if err != nil {
		t.Fatal(err)
	}
	if !report.HostMapped || report.Iface != "eth0" || report.End != sampleBoundary || report.Step != 60 || report.Minutes != 15 {
		t.Fatalf("unexpected metadata: %+v", report)
	}
	for _, samples := range [][]*float64{report.CPU, report.Mem, report.RX, report.TX, report.Power, report.Age} {
		if len(samples) != 16 {
			t.Fatalf("series has %d points, want 16", len(samples))
		}
	}
	checkSample(t, report.CPU, 0, 17.4)
	checkSample(t, report.CPU, 2, 0)
	checkSample(t, report.CPU, 15, 21)
	checkSample(t, report.Mem, 0, 55.8)
	checkSample(t, report.RX, 0, 0.8)
	checkSample(t, report.Power, 0, 1)
	checkSample(t, report.Power, 2, 0)
	checkSample(t, report.Power, 3, 2)
	checkSample(t, report.Age, 0, 21.1)
	checkSample(t, report.Age, 2, 130)
	if report.CPU[1] != nil || report.CPU[3] != nil || report.CPU[4] != nil ||
		report.Power[1] != nil || report.Power[4] != nil || report.Age[1] != nil {
		t.Fatal("missing, off-grid, ambiguous, or invalid sample was filled")
	}
	for _, sample := range report.TX {
		if sample != nil {
			t.Fatal("failed query was filled")
		}
	}
	if requests.Load() != 6 {
		t.Fatalf("got %d upstream queries, want 6", requests.Load())
	}

	*report.CPU[0] = -1
	cached, err := client.Read(context.Background(), "machine-1", 15)
	if err != nil || requests.Load() != 6 {
		t.Fatalf("cached read got %v and %d requests", err, requests.Load())
	}
	checkSample(t, cached.CPU, 0, 17.4)
}

func TestReadUnmappedKeepsAMTAndEscapesIdentifier(t *testing.T) {
	var requests atomic.Int32
	id := `synthetic",other="matcher`
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		expr := request.URL.Query().Get("query")
		if !strings.Contains(expr, `{job="amtcommander",machine_id=`+strconv.Quote(id)+"}") ||
			!strings.Contains(expr, "amtcommander_machine_") || strings.Contains(expr, "node_") {
			t.Errorf("unexpected query %q", expr)
		}
		writeMatrix(t, response)
	}))
	defer server.Close()
	client := testClient(t, server.URL, testMapping)

	report, err := client.Read(context.Background(), id, 60)
	if err != nil || report.HostMapped || report.Iface != "" || len(report.Power) != 61 || len(report.CPU) != 61 {
		t.Fatalf("unexpected unmapped report: %+v, %v", report, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("got %d upstream queries, want 2", requests.Load())
	}
	for _, minutes := range []int{-1, 0, 5, 30, 61, 1440} {
		if _, err := client.Read(context.Background(), id, minutes); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("minutes=%d: %v", minutes, err)
		}
	}
	if _, err := client.Read(context.Background(), "invalid\nid", 60); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("accepted a machine ID containing a newline: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatal("invalid reads reached Prometheus")
	}
}

func TestReadCoalescesFlightsAndBoundsDistinctRequests(t *testing.T) {
	var requests atomic.Int32
	received := make(chan struct{}, 16)
	release := make(chan struct{})
	var unblock sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		received <- struct{}{}
		select {
		case <-release:
			writeMatrix(t, response)
		case <-request.Context().Done():
		}
	}))
	defer func() {
		unblock.Do(func() { close(release) })
		server.Close()
	}()
	client := testClient(t, server.URL, "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	results := make(chan error, 12)
	for i := range maxConcurrentReads {
		go func() {
			_, err := client.Read(ctx, fmt.Sprintf("machine-%d", i), 15)
			results <- err
		}()
	}
	for range 2 * maxConcurrentReads {
		select {
		case <-received:
		case <-ctx.Done():
			t.Fatal("admitted queries did not begin")
		}
	}
	report, err := client.Read(ctx, "too-many", 15)
	if !errors.Is(err, ErrUnavailable) || len(report.Power) != 16 || len(report.CPU) != 16 {
		t.Fatalf("overloaded read returned %+v, %v", report, err)
	}

	for range 8 {
		go func() {
			_, err := client.Read(ctx, "machine-0", 15)
			results <- err
		}()
	}
	unblock.Do(func() { close(release) })
	for range maxConcurrentReads + 8 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("coalesced reads did not complete")
		}
	}
	if requests.Load() != 2*maxConcurrentReads {
		t.Fatalf("got %d upstream requests, want %d", requests.Load(), 2*maxConcurrentReads)
	}
}

func TestReadRejectsRedirectAndBoundsResponses(t *testing.T) {
	var redirected atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		redirected.Store(true)
		writeMatrix(t, response)
	}))
	defer other.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if strings.Contains(request.URL.Query().Get("query"), "power_state") {
			http.Redirect(response, request, other.URL, http.StatusFound)
			return
		}
		fmt.Fprint(response, strings.Repeat(" ", maxResponseBytes+1))
	}))
	defer upstream.Close()

	client := testClient(t, upstream.URL, "")
	report, err := client.Read(context.Background(), "machine-1", 15)
	if redirected.Load() {
		t.Fatal("client followed upstream redirect")
	}
	if !errors.Is(err, ErrUnavailable) || len(report.Age) != 16 || report.Age[0] != nil || report.Power[0] != nil {
		t.Fatalf("upstream failures returned %+v, %v", report, err)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	credentials := url.URL{Scheme: "https", Host: "example.test", User: url.UserPassword("fixture-user", "fixture-password")}
	noHostname := url.URL{Scheme: "https", Host: ":443"}
	for _, base := range []string{
		"", "/metrics", "file:///tmp/example", "https://", noHostname.String(),
		credentials.String(), "https://example.test:70000", "https://example.test?query=x",
		"https://example.test?", "https://example.test#fragment", "https://example.test#",
	} {
		if _, err := New(base, ""); err == nil {
			t.Errorf("accepted URL %q", base)
		}
	}
	for _, mapping := range []string{
		"null", "[]", "{}", testMapping, testMapping + "true",
		`{"machine-1":{"job":"node","instance":"host:9100"}}`,
		`{"machine-1":{"job":"node","instance":"host:9100","interface":"eth0","disk":"sda"}}`,
		`{"machine-1":{"job":"node","instance":"host:9100","interface":" eth0"}}`,
	} {
		client, err := New("https://example.test", mapping)
		valid := mapping == "{}" || mapping == testMapping
		if (err == nil) != valid {
			t.Errorf("mapping %s: %v", mapping, err)
		}
		if client != nil {
			client.http.CloseIdleConnections()
		}
	}
}

func checkSample(t *testing.T, samples []*float64, index int, want float64) {
	t.Helper()
	if value := samples[index]; value == nil || *value != want {
		t.Errorf("sample %d: %v, want %v", index, value, want)
	}
}
