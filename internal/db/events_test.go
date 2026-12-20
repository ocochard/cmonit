package db

import (
	"path/filepath"
	"testing"

	"github.com/ocochard/cmonit/internal/parser"
)

func statusWithEvents(evs ...parser.MonitEvent) *parser.MonitStatus {
	return &parser.MonitStatus{
		Server: parser.Server{ID: "h1", LocalHostname: "web01", Incarnation: 1, Uptime: 100, Poll: 30,
			HTTPD: parser.HTTPDInfo{Address: "127.0.0.1", Port: 2812}},
		Platform: parser.Platform{Name: "FreeBSD", CPU: 1},
		Events:   evs,
	}
}

// A replayed event (same host, service, subtype, collected time) is stored
// once; a different subtype or collected time is a new row.
func TestStoreMonitEventDedupe(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ev := parser.MonitEvent{CollectedSec: 1700000000, CollectedUsec: 5, Service: "sys", Class: 2, Subtype: 28, State: 1, Message: "m"}
	other := ev
	other.Subtype = 26
	later := ev
	later.CollectedUsec = 6

	for i := 0; i < 3; i++ {
		if err := StoreMonitStatus(d, statusWithEvents(ev)); err != nil {
			t.Fatal(err)
		}
	}
	if err := StoreMonitStatus(d, statusWithEvents(other, later)); err != nil {
		t.Fatal(err)
	}

	var n, sub int
	d.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	if n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
	d.QueryRow(`SELECT event_type FROM events WHERE event_subtype = 28 LIMIT 1`).Scan(&sub)
	if sub != 2 {
		t.Fatalf("event_type = %d, want legacy class 2", sub)
	}
}

func TestMigrateV18AddsEventColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	d, err := InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(`DROP INDEX idx_events_dedupe`)
	for _, c := range []string{"event_subtype", "state", "collected_us"} {
		if _, err := d.Exec("ALTER TABLE events DROP COLUMN " + c); err != nil {
			t.Fatal(err)
		}
	}
	rollBackVersionTo(t, d, 18)
	d.Close()

	d, err = InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('events') WHERE name IN ('event_subtype','state','collected_us')`).Scan(&n)
	if n != 3 {
		t.Fatalf("columns = %d, want 3", n)
	}
	if v, _ := getSchemaVersion(d); v != currentSchemaVersion {
		t.Fatalf("version = %d", v)
	}
}
