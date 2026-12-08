// Package telemetry reads a fixed set of AMT and host metrics from Prometheus.
package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	stepSeconds        = 60
	queryTimeout       = 3 * time.Second
	maxConcurrentReads = 3
	cacheEntries       = 64
	cacheTTL           = 20 * time.Second
	failedCacheTTL     = 3 * time.Second
)

var (
	ErrInvalidRequest = errors.New("invalid telemetry request")
	ErrUnavailable    = errors.New("telemetry unavailable")
)

// Report contains values at one-minute intervals from End-Minutes*Step to End.
// End is a Unix timestamp in seconds. Missing samples are nil.
type Report struct {
	End        int64      `json:"end"`
	Step       int        `json:"step"`
	Minutes    int        `json:"minutes"`
	HostMapped bool       `json:"hostMapped"`
	Iface      string     `json:"iface,omitempty"`
	CPU        []*float64 `json:"cpu"`
	Mem        []*float64 `json:"mem"`
	RX         []*float64 `json:"rx"`
	TX         []*float64 `json:"tx"`
	Power      []*float64 `json:"power"`
	Age        []*float64 `json:"age"`
}

type hostMapping struct {
	Job       string `json:"job"`
	Instance  string `json:"instance"`
	Interface string `json:"interface"`
}

type reportKey struct {
	id      string
	minutes int
	end     int64
}

type readResult struct {
	report Report
	err    error
}

type cachedReport struct {
	readResult
	expires time.Time
}

type pendingRead struct {
	done chan struct{}
	readResult
}

// Client shares identical reads and bounds the number of reads and cached reports.
type Client struct {
	endpoint string
	mappings map[string]hostMapping
	http     *http.Client
	now      func() time.Time

	mu      sync.Mutex
	cache   map[reportKey]cachedReport
	pending map[reportKey]*pendingRead
}

// New configures a trusted operator-supplied Prometheus endpoint and optional
// JSON map from machine ID to an exact node-exporter job, instance and interface.
func New(baseURL, mappingsJSON string) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") ||
		base.Hostname() == "" || base.User != nil || base.RawQuery != "" ||
		base.ForceQuery || strings.Contains(baseURL, "#") {
		return nil, errors.New("invalid Prometheus base URL")
	}
	if port := base.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return nil, errors.New("invalid Prometheus base URL")
		}
	}
	mappings, err := parseHostMappings(mappingsJSON)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: queryTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:    queryTimeout,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConnsPerHost:    maxConcurrentReads * 6,
		MaxResponseHeaderBytes: 16 << 10,
		ForceAttemptHTTP2:      true,
	}
	return &Client{
		endpoint: base.JoinPath("api", "v1", "query_range").String(),
		mappings: mappings,
		http: &http.Client{
			Transport: transport,
			Timeout:   queryTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:     time.Now,
		cache:   make(map[reportKey]cachedReport),
		pending: make(map[reportKey]*pendingRead),
	}, nil
}

func parseHostMappings(raw string) (map[string]hostMapping, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	invalid := errors.New("invalid Prometheus host mappings")
	if len(raw) > 256<<10 {
		return nil, invalid
	}
	var mappings map[string]hostMapping
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&mappings); err != nil || mappings == nil {
		return nil, invalid
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, invalid
	}
	for id, mapping := range mappings {
		if !validLabel(id, 128) || !validLabel(mapping.Job, 128) ||
			!validLabel(mapping.Instance, 256) || !validLabel(mapping.Interface, 128) {
			return nil, invalid
		}
	}
	return mappings, nil
}

func validLabel(value string, maxLength int) bool {
	return value != "" && len(value) <= maxLength && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

func (key reportKey) newReport(mapping hostMapping, mapped bool) Report {
	return Report{
		End: key.end, Step: stepSeconds, Minutes: key.minutes,
		HostMapped: mapped, Iface: mapping.Interface,
		CPU: make([]*float64, key.minutes+1), Mem: make([]*float64, key.minutes+1),
		RX: make([]*float64, key.minutes+1), TX: make([]*float64, key.minutes+1),
		Power: make([]*float64, key.minutes+1), Age: make([]*float64, key.minutes+1),
	}
}

// Read loads the selected 15- or 60-minute window. A failed query leaves gaps
// in its own series. ErrUnavailable means all queries failed or the read is busy.
func (c *Client) Read(ctx context.Context, machineID string, minutes int) (Report, error) {
	if (minutes != 15 && minutes != 60) || !validLabel(machineID, 128) {
		return Report{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	now := c.now()
	key := reportKey{id: machineID, minutes: minutes, end: now.Truncate(time.Minute).Unix()}
	mapping, mapped := c.mappings[machineID]

	c.mu.Lock()
	if entry, ok := c.cache[key]; ok && now.Before(entry.expires) {
		c.mu.Unlock()
		return entry.report.copy(), entry.err
	}
	pending := c.pending[key]
	if pending == nil {
		if len(c.pending) >= maxConcurrentReads {
			c.mu.Unlock()
			return key.newReport(mapping, mapped), ErrUnavailable
		}
		pending = &pendingRead{done: make(chan struct{})}
		c.pending[key] = pending
		go c.load(key, pending, mapping, mapped)
	}
	c.mu.Unlock()

	select {
	case <-pending.done:
		return pending.report.copy(), pending.err
	case <-ctx.Done():
		return Report{}, ctx.Err()
	}
}

func (c *Client) load(key reportKey, pending *pendingRead, mapping hostMapping, mapped bool) {
	// All callers share this bounded read even if the first caller disconnects.
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	result, complete := c.fetch(ctx, key, mapping, mapped)
	ttl := failedCacheTTL
	if complete {
		ttl = cacheTTL
	}
	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, key)
	var oldestKey reportKey
	var oldestExpiry time.Time
	for cachedKey, entry := range c.cache {
		if !now.Before(entry.expires) {
			delete(c.cache, cachedKey)
		} else if oldestExpiry.IsZero() || entry.expires.Before(oldestExpiry) {
			oldestKey, oldestExpiry = cachedKey, entry.expires
		}
	}
	if len(c.cache) >= cacheEntries {
		delete(c.cache, oldestKey)
	}
	c.cache[key] = cachedReport{readResult: result, expires: now.Add(ttl)}
	pending.readResult = result
	close(pending.done)
}

func (r Report) copy() Report {
	r.CPU = copySamples(r.CPU)
	r.Mem = copySamples(r.Mem)
	r.RX = copySamples(r.RX)
	r.TX = copySamples(r.TX)
	r.Power = copySamples(r.Power)
	r.Age = copySamples(r.Age)
	return r
}

func copySamples(samples []*float64) []*float64 {
	cloned := make([]*float64, len(samples))
	for i, sample := range samples {
		if sample != nil {
			value := *sample
			cloned[i] = &value
		}
	}
	return cloned
}
