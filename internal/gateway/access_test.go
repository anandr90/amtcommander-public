package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedOriginAndActor(t *testing.T) {
	p, _ := Prefixes("198.51.100.0/24")
	a := Access{Origin: "https://amt.example.test", Proxies: p}
	for _, test := range []struct {
		peer, origin, uid string
		want              int
	}{
		{"198.51.100.2:999", "https://amt.example.test", "actor", 200},
		{"192.0.2.2:999", "https://amt.example.test", "actor", 401},
		{"198.51.100.2:999", "https://wrong.example.test", "actor", 403},
		{"198.51.100.2:999", "https://amt.example.test", "", 401},
	} {
		r := httptest.NewRequest("POST", "https://amt.example.test/api/machines", nil)
		r.RemoteAddr = test.peer
		r.Header.Set("Origin", test.origin)
		r.Header.Set("X-Authentik-Uid", test.uid)
		w := httptest.NewRecorder()
		a.WithIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if Actor(r) != "actor" {
				t.Error("wrong actor")
			}
		})).ServeHTTP(w, r)
		if w.Code != test.want {
			t.Errorf("%+v: status %d", test, w.Code)
		}
	}
}
