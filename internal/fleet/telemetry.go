package fleet

import (
	"context"
	"net/http"
	"net/url"

	"github.com/anandr90/amtcommander-public/internal/telemetry"
)

type TelemetryReader interface {
	Read(context.Context, string, int) (telemetry.Report, error)
}

// RegisterTelemetry keeps time-series reads behind the fleet's normal identity
// check. Only currently enrolled machine IDs can initiate a query.
func (s *Service) RegisterTelemetry(mux *http.ServeMux, reader TelemetryReader) {
	mux.HandleFunc("GET /api/machines/{id}/telemetry", s.route(func(w http.ResponseWriter, r *http.Request, _ string) error {
		params, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return badRequest("invalid telemetry query")
		}
		minutes := 60
		if len(params) != 0 {
			v := params["minutes"]
			if len(params) != 1 || len(v) != 1 || (v[0] != "15" && v[0] != "60") {
				return badRequest("minutes must be 15 or 60")
			}
			if v[0] == "15" {
				minutes = 15
			}
		}
		id := r.PathValue("id")
		var exists int
		if err := s.db.QueryRowContext(r.Context(), "SELECT 1 FROM machines WHERE id=?", id).Scan(&exists); err != nil {
			return err
		}
		if reader == nil {
			return unavailable("Prometheus telemetry is not configured")
		}
		report, err := reader.Read(r.Context(), id, minutes)
		if err != nil {
			return &apiProblem{http.StatusBadGateway, "Prometheus telemetry is temporarily unavailable"}
		}
		writeJSON(w, http.StatusOK, report)
		return nil
	}))
}
