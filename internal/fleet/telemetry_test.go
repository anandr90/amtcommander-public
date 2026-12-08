package fleet

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/anandr90/amtcommander-public/internal/simulator"
	"github.com/anandr90/amtcommander-public/internal/telemetry"
)

type sampleReader struct {
	calls   int
	machine string
	window  int
	err     error
}

func (s *sampleReader) Read(_ context.Context, id string, minutes int) (telemetry.Report, error) {
	s.calls++
	s.machine = id
	s.window = minutes
	return telemetry.Report{}, s.err
}

func TestTelemetryRoute(t *testing.T) {
	s := openTest(t, testOptions(t, simulator.New()))
	m := enroll(t, s, checkInput{Address: "node-01.example.test", Username: "operator", Password: "example"})
	path := "/api/machines/" + m.ID + "/telemetry"
	reader := &sampleReader{}
	mux := http.NewServeMux()
	s.RegisterTelemetry(mux, reader)
	request(t, mux, "GET", path, "", "", 401, nil)
	request(t, mux, "GET", "/api/machines/absent/telemetry", "operator", "", 404, nil)
	for _, q := range []string{"?minutes=1", "?minutes=15&minutes=60", "?minutes=", "?query=up", "?minutes=15&extra=1", "?minutes=%ZZ"} {
		request(t, mux, "GET", path+q, "operator", "", 400, nil)
	}
	if reader.calls != 0 {
		t.Fatal("rejected request queried telemetry")
	}
	request(t, mux, "GET", path+"?minutes=15", "operator", "", 200, nil)
	if reader.machine != m.ID || reader.window != 15 {
		t.Fatal("wrong query scope")
	}
	request(t, mux, "GET", path, "operator", "", 200, nil)
	if reader.window != 60 {
		t.Fatal("unexpected default window")
	}
	reader.err = errors.New("sensitive upstream detail")
	body := request(t, mux, "GET", path, "operator", "", 502, nil)
	if strings.Contains(body, reader.err.Error()) {
		t.Fatal("disclosed upstream error")
	}
	noReader := http.NewServeMux()
	s.RegisterTelemetry(noReader, nil)
	request(t, noReader, "GET", path, "operator", "", 503, nil)
}
