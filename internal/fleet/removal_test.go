package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/anandr90/amtcommander-public/internal/simulator"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveMachine(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, testOptions(t, simulator.New()))
	var revoked string
	mux := http.NewServeMux()
	s.Register(mux, func(id string) { revoked = id })
	var profile Profile
	request(t, mux, "POST", "/api/profiles", "operator", `{"name":"Shared","username":"admin","password":"fixture"}`, 201, &profile)
	shared := enroll(t, s, checkInput{Name: "Offline", Address: "offline.example.test", ProfileID: profile.ID})
	removed := enroll(t, s, checkInput{Name: "Retiring", Address: "node-01.example.test", Username: "operator", Password: "fixture"})
	op, err := s.submitPower(ctx, "operator", removed.ID, "receipt-key", "off", removed.Address)
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s)
	for _, m := range []Machine{removed, shared} {
		url := "/api/machines/" + m.ID
		body, _ := json.Marshal(map[string]string{"expectedName": m.Name, "expectedAddress": m.Address})
		request(t, mux, "DELETE", url, "", string(body), 401, nil)
		request(t, mux, "DELETE", url, "operator", `{"expectedName":"stale","expectedAddress":"old.example.test"}`, 409, nil)
		if revoked == m.ID {
			t.Fatal("revoked on failed confirmation")
		}
		request(t, mux, "DELETE", url, "operator", string(body), 204, nil)
		if revoked != m.ID {
			t.Fatal("missing revocation")
		}
		request(t, mux, "GET", url, "operator", "", 404, nil)
		request(t, mux, "DELETE", url, "operator", string(body), 404, nil)
		if _, err = s.Resolve(ctx, m.ID); err == nil {
			t.Fatal("resolved deleted machine")
		}
	}
	var count int
	for _, tst := range []struct {
		query string
		want  int
	}{
		{"select count(*) from machines", 0}, {"select count(*) from profiles", 1},
		{"select count(*) from credentials where id like 'machine:%'", 0},
		{"select count(*) from credentials where id like 'profile:%'", 1},
		{"select count(*) from audit where action='delete-machine'", 2},
	} {
		if err = s.db.QueryRow(tst.query).Scan(&count); err != nil || count != tst.want {
			t.Errorf("%s: %d %v", tst.query, count, err)
		}
	}
	var receipt Operation
	request(t, mux, "GET", "/api/operations/"+op.ID, "operator", "", 200, &receipt)
	if receipt.MachineID != removed.ID {
		t.Fatal("receipt lost original machine")
	}
	again := enroll(t, s, checkInput{Name: removed.Name, Address: removed.Address, ProfileID: profile.ID})
	if again.ID == removed.ID {
		t.Fatal("old enrollment reused")
	}
}

func TestLegacyOperationHistoryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := strings.Replace(schema, "machine_id TEXT NOT NULL,", "machine_id TEXT NOT NULL REFERENCES machines(id),", 1)
	_, err = db.Exec(legacy + `
        INSERT INTO machines(id,address,manual,state) VALUES('retired','example',0,'{}');
        INSERT INTO operations(id,actor,idempotency_key,machine_id,revision,action,status,initial_power,created_at,updated_at) VALUES('receipt','user','key','retired',1,'on','accepted','off',1,2);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("DELETE FROM machines WHERE id='retired'"); err != nil {
		t.Fatal(err)
	}
	var id string
	if err = db.QueryRow("SELECT machine_id FROM operations WHERE id='receipt' AND idempotency_key='key'").Scan(&id); err != nil || id != "retired" {
		t.Fatalf("receipt migration %q %v", id, err)
	}
}
