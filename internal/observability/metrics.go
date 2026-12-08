// Package observability exposes fleet telemetry to a trusted Prometheus scraper.
package observability

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anandr90/amtcommander-public/internal/fleet"
)

const (
	machineStatus      = "amtcommander_machine_status"
	machineLastResult  = "amtcommander_machine_last_result"
	machineLastAttempt = "amtcommander_machine_last_attempt_timestamp_seconds"
	machineLastSuccess = "amtcommander_machine_last_success_timestamp_seconds"
	machinePower       = "amtcommander_machine_power_state"
	requestsTotal      = "amtcommander_requests_total"
	pollInFlight       = "amtcommander_poll_in_flight"
)

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// Handler serves a point-in-time fleet snapshot without initiating device operations.
func Handler(snapshot func(context.Context) (fleet.MetricsSnapshot, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		current, err := snapshot(r.Context())
		if err != nil {
			http.Error(w, "metrics snapshot unavailable", http.StatusServiceUnavailable)
			return
		}

		var body bytes.Buffer
		writeMachineMetrics(&body, current.Machines)
		writeRequestMetrics(&body, current.Requests)
		metricHeader(&body, pollInFlight, "gauge", "AMT read-only checks currently in flight across all sources.")
		fmt.Fprintf(&body, "%s %d\n", pollInFlight, current.PollInFlight)

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
}

func metricHeader(body *bytes.Buffer, name, metricType, help string) {
	fmt.Fprintf(body, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, metricType)
}

func writeMachineMetrics(body *bytes.Buffer, machines []fleet.Machine) {
	metricHeader(body, machineStatus, "gauge", "Recorded fleet verification status for each machine.")
	for _, machine := range machines {
		status := "unknown"
		switch machine.Status {
		case "pending", "verified", "attention":
			status = machine.Status
		}
		fmt.Fprintf(body, "%s{machine_id=\"%s\",status=\"%s\"} 1\n", machineStatus, labelEscaper.Replace(machine.ID), status)
	}

	metricHeader(body, machineLastResult, "gauge", "Latest recorded verification result for each machine.")
	for _, machine := range machines {
		result := "unknown"
		switch machine.LastResult {
		case "success", "unreachable", "auth", "trust", "identity":
			result = machine.LastResult
		}
		fmt.Fprintf(body, "%s{machine_id=\"%s\",result=\"%s\"} 1\n", machineLastResult, labelEscaper.Replace(machine.ID), result)
	}

	metricHeader(body, machineLastAttempt, "gauge", "Unix timestamp of the last recorded verification attempt.")
	for _, machine := range machines {
		writeTimestamp(body, machineLastAttempt, machine.ID, machine.LastAttemptAt)
	}

	metricHeader(body, machineLastSuccess, "gauge", "Unix timestamp of the last successful verification.")
	for _, machine := range machines {
		writeTimestamp(body, machineLastSuccess, machine.ID, machine.LastSuccessAt)
	}

	metricHeader(body, machinePower, "gauge", "Freshly observed power state: 0 off, 1 on, 2 sleep. Omitted when unknown or stale.")
	for _, machine := range machines {
		// Snapshot already applies fleet's verification and power freshness checks.
		var value int
		switch machine.Power {
		case "off":
			value = 0
		case "on":
			value = 1
		case "sleep":
			value = 2
		default:
			continue
		}
		fmt.Fprintf(body, "%s{machine_id=\"%s\"} %d\n", machinePower, labelEscaper.Replace(machine.ID), value)
	}
}

func writeTimestamp(body *bytes.Buffer, name, id string, at *time.Time) {
	if at == nil {
		return
	}
	seconds := float64(at.Unix()) + float64(at.Nanosecond())/float64(time.Second)
	fmt.Fprintf(body, "%s{machine_id=\"%s\"} %s\n", name, labelEscaper.Replace(id), strconv.FormatFloat(seconds, 'f', -1, 64))
}

func writeRequestMetrics(body *bytes.Buffer, requests []fleet.RequestMetric) {
	metricHeader(body, requestsTotal, "counter", "Completed AMT driver requests since process start by operation, source, and outcome.")
	counts := make(map[[3]string]uint64, len(requests))
	for _, request := range requests {
		counts[[3]string{request.Operation, request.Source, request.Outcome}] = request.Count
	}

	// Emit only bounded labels and initialize each series before the first request.
	groups := [...]struct{ operation, source string }{
		{"probe", "draft"}, {"probe", "manual"}, {"probe", "scheduled"}, {"power", "operator"}, {"enable-kvm", "operator"},
	}
	for _, group := range groups {
		for _, outcome := range [...]string{"success", "unreachable", "auth", "trust", "identity", "unknown", "unsupported", "rejected"} {
			count := counts[[3]string{group.operation, group.source, outcome}]
			fmt.Fprintf(body, "%s{operation=\"%s\",source=\"%s\",outcome=\"%s\"} %d\n", requestsTotal, group.operation, group.source, outcome, count)
		}
	}
}
