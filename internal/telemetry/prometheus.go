package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
)

const maxResponseBytes = 256 << 10

type rangeQuery struct {
	expr    string
	samples []*float64
	power   bool
}

func (c *Client) fetch(ctx context.Context, key reportKey, mapping hostMapping, mapped bool) (readResult, bool) {
	report := key.newReport(mapping, mapped)
	amt := `{job="amtcommander",machine_id=` + strconv.Quote(key.id) + `}`
	queries := []rangeQuery{
		{expr: recent("amtcommander_machine_power_state" + amt), samples: report.Power, power: true},
		{expr: "clamp_min(time() - " + recent("amtcommander_machine_last_success_timestamp_seconds"+amt) + ", 0)", samples: report.Age},
	}
	if mapped {
		host := `{job=` + strconv.Quote(mapping.Job) + `,instance=` + strconv.Quote(mapping.Instance)
		idle := "node_cpu_seconds_total" + host + `,mode="idle"}`
		available := recent("node_memory_MemAvailable_bytes" + host + "}")
		total := recent("node_memory_MemTotal_bytes" + host + "}")
		nic := host + `,device=` + strconv.Quote(mapping.Interface) + `}`
		queries = append(queries,
			rangeQuery{expr: "clamp(100 * (1 - avg(" + recentRate(idle) + ")), 0, 100)", samples: report.CPU},
			rangeQuery{expr: "clamp(100 * (1 - " + available + " / (" + total + " > 0)), 0, 100)", samples: report.Mem},
			rangeQuery{expr: recentRate("node_network_receive_bytes_total"+nic) + " * 8 / 1000000", samples: report.RX},
			rangeQuery{expr: recentRate("node_network_transmit_bytes_total"+nic) + " * 8 / 1000000", samples: report.TX},
		)
	}

	completed := make(chan bool, len(queries))
	for _, query := range queries {
		go func() { completed <- c.readRange(ctx, key, query) }()
	}
	succeeded := 0
	for range queries {
		if <-completed {
			succeeded++
		}
	}
	result := readResult{report: report}
	if succeeded == 0 {
		result.err = ErrUnavailable
	}
	return result, succeeded == len(queries)
}

func recent(selector string) string {
	return "(" + selector + " and " + scrapeFreshness(selector) + ")"
}

func recentRate(selector string) string {
	return "(rate(" + selector + "[5m]) and " + scrapeFreshness(selector) + ")"
}

func scrapeFreshness(selector string) string {
	// A rolling rate can still return values after collection stops. Require a
	// recent scrape and honor Prometheus stale markers even inside that window.
	return "(time() - timestamp(" + selector + ") <= 90)"
}

func (c *Client) readRange(ctx context.Context, key reportKey, query rangeQuery) bool {
	start := key.end - int64(key.minutes*stepSeconds)
	params := url.Values{
		"query":   {query.expr},
		"start":   {strconv.FormatInt(start, 10)},
		"end":     {strconv.FormatInt(key.end, 10)},
		"step":    {strconv.Itoa(stepSeconds)},
		"timeout": {"2s"},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return false
	}
	response, err := c.http.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return false
	}

	var envelope struct {
		Status string
		Data   struct {
			ResultType string
			Result     []struct{ Values [][]json.RawMessage }
		}
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Status != "success" ||
		envelope.Data.ResultType != "matrix" || envelope.Data.Result == nil {
		return false
	}

	seen := make([]bool, len(query.samples))
	for _, series := range envelope.Data.Result {
		for _, point := range series.Values {
			if len(point) != 2 {
				continue
			}
			var stamp float64
			var value string
			if json.Unmarshal(point[0], &stamp) != nil || stamp < float64(start) || stamp > float64(key.end) ||
				math.Trunc(stamp) != stamp || json.Unmarshal(point[1], &value) != nil {
				continue
			}
			offset := int64(stamp) - start
			if offset%stepSeconds != 0 {
				continue
			}
			index := int(offset / stepSeconds)
			if seen[index] {
				// Two samples for the same metric and step are ambiguous.
				query.samples[index] = nil
				continue
			}
			seen[index] = true
			number, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(number) || math.IsInf(number, 0) ||
				(query.power && number != 0 && number != 1 && number != 2) {
				continue
			}
			query.samples[index] = &number
		}
	}
	return true
}
